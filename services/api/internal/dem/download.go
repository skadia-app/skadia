package dem

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"golang.org/x/sync/errgroup"

	"github.com/skadia-app/skadia/services/api/internal/extproc"
	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
)

// TileStatus tracks whether an HGT cell is land or ocean on Copernicus.
// Persisted as .tile_status.json in the output directory.
type TileStatus struct {
	mu     sync.Mutex
	status map[string]string // cell filename (e.g. "N47E011.hgt") → "land" | "ocean"
	path   string
}

const (
	tileStatusLand  = "land"
	tileStatusOcean = "ocean"
)

// LoadTileStatus loads or creates the tile status manifest.
func LoadTileStatus(outputDir string) *TileStatus {
	ts := &TileStatus{
		status: make(map[string]string),
		path:   filepath.Join(outputDir, ".tile_status.json"),
	}
	data, err := os.ReadFile(ts.path)
	if err == nil {
		if jsonErr := json.Unmarshal(data, &ts.status); jsonErr != nil {
			slog.Warn("dem: corrupt tile status manifest, starting fresh", "path", ts.path, "error", jsonErr)
		}
	}
	return ts
}

func (ts *TileStatus) Get(cellFile string) (string, bool) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	s, ok := ts.status[cellFile]
	return s, ok
}

func (ts *TileStatus) Set(cellFile, status string) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.status[cellFile] = status
}

// Save persists the manifest to disk (atomic write).
func (ts *TileStatus) Save() error {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	data, err := json.MarshalIndent(ts.status, "", "  ")
	if err != nil {
		return err
	}
	tmp := ts.path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	f.Close()
	return os.Rename(tmp, ts.path)
}

// LandTilesForCells returns the subset of cells known to be land tiles.
// Unknown cells (not in manifest) are NOT counted as land.
func (ts *TileStatus) LandTilesForCells(cells []HGTCell) []HGTCell {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	var land []HGTCell
	for _, c := range cells {
		if ts.status[c.FileName()] == tileStatusLand {
			land = append(land, c)
		}
	}
	return land
}

// HasManifest returns true if the manifest exists and has entries.
func (ts *TileStatus) HasManifest() bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return len(ts.status) > 0
}

// DEMSourceConfig describes a downloadable DEM source.
type DEMSourceConfig struct {
	ID          string // "glo30"
	Label       string // "Copernicus GLO-30"
	ResolutionM int    // 30
	BaseURL     string // S3 base
	OutputDir   string // "/data/dem/glo30"
	TempDir     string // "/data/dem/glo30_tiles" (GeoTIFF cache, cleaned after convert)
	// SkipDiskCheck skips the free-space check of the whole call (the caller
	// checked the space itself, or the admin chose to start anyway).
	SkipDiskCheck bool
	// Client is the download client; nil = a client allowing only the host
	// of BaseURL.
	Client *httpfetch.Client
}

// DefaultGLO30 returns the Copernicus GLO-30 configuration.
func DefaultGLO30(dataDir string) DEMSourceConfig {
	return DEMSourceConfig{
		ID:          "glo30",
		Label:       "Copernicus GLO-30",
		ResolutionM: 30,
		BaseURL:     "https://copernicus-dem-30m.s3.eu-central-1.amazonaws.com",
		OutputDir:   filepath.Join(dataDir, "glo30"),
		TempDir:     filepath.Join(dataDir, "glo30_tiles"),
	}
}

// CopernicusURL builds the S3 URL for a given HGT cell.
func CopernicusURL(baseURL string, cell HGTCell) string {
	latPrefix := "N"
	latAbs := cell.Lat
	if cell.Lat < 0 {
		latPrefix = "S"
		latAbs = -cell.Lat
	}
	lonPrefix := "E"
	lonAbs := cell.Lon
	if cell.Lon < 0 {
		lonPrefix = "W"
		lonAbs = -cell.Lon
	}
	name := fmt.Sprintf("Copernicus_DSM_COG_10_%s%02d_00_%s%03d_00_DEM",
		latPrefix, latAbs, lonPrefix, lonAbs)
	return fmt.Sprintf("%s/%s/%s.tif", baseURL, name, name)
}

// DownloadResult summarizes a DEM download job.
type DownloadResult struct {
	Downloaded int
	Skipped    int // already existed
	OceanSkip  int // 404 = ocean tile
	Failed     int
}

// CellOutcome is the result of one HGT cell in DownloadCells.
type CellOutcome string

// Cell outcomes. A failed cell is never NoData: only a 404 from the source
// (now or recorded in the manifest earlier) means the cell has no data.
const (
	CellDownloaded CellOutcome = "downloaded"
	CellSkipped    CellOutcome = "skipped" // HGT file already present
	CellNoData     CellOutcome = "no_data" // no source tile (ocean)
	CellFailed     CellOutcome = "failed"
)

// CellResult is the outcome of one cell.
type CellResult struct {
	Cell    HGTCell
	Outcome CellOutcome
	// Bytes is the size of the HGT file written (downloaded) or found
	// (skipped).
	Bytes int64
	// Err is set for CellFailed.
	Err error
}

// minFreeBytesPerCell is the space the whole-call disk check asks for per
// missing cell (HGT result).
const minFreeBytesPerCell = 25 * 1024 * 1024

// DownloadMissingTiles downloads and converts missing HGT tiles for the given cells.
// Uses a tile status manifest (.tile_status.json) to track land vs ocean tiles.
// Known ocean tiles are skipped without HTTP requests. New discoveries are persisted.
// progress is called after each tile with (completed, total).
//
// Deprecated: counting wrapper for the legacy handlers; use DownloadCells for
// per-cell outcomes.
func DownloadMissingTiles(ctx context.Context, cfg DEMSourceConfig, cells []HGTCell,
	progress func(completed, total int64)) (DownloadResult, error) {
	results, err := DownloadCells(ctx, cfg, cells, progress)
	if err != nil {
		return DownloadResult{}, err
	}
	var res DownloadResult
	for _, r := range results {
		switch r.Outcome {
		case CellDownloaded:
			res.Downloaded++
		case CellSkipped:
			res.Skipped++
		case CellNoData:
			res.OceanSkip++
		default:
			res.Failed++
		}
	}
	return res, nil
}

// DownloadCells downloads and converts the HGT files of cells and returns one
// result per cell, in the order of cells. Present HGT files are skipped;
// cells recorded as ocean in the manifest are CellNoData without a request.
// A 404 is CellNoData and recorded in the manifest; every other problem is
// CellFailed with its error, and the other cells continue.
//
// The GeoTIFF and the converted file are written in a directory of this call
// under TempDir, and the HGT file is renamed into OutputDir, so an
// interrupted conversion never leaves a partial HGT file that a later run
// would take as present.
//
// progress (may be nil) is called with (finished, number of cells that need
// a download), from several goroutines at once. The returned error is set only when the call as a whole
// failed: directories, the disk check (unless cfg.SkipDiskCheck) or a done
// ctx (results are then returned with CellFailed for unfinished cells).
func DownloadCells(ctx context.Context, cfg DEMSourceConfig, cells []HGTCell,
	progress func(completed, total int64)) ([]CellResult, error) {
	if cfg.Client == nil {
		cfg.Client = httpfetch.New(httpfetch.Options{AllowedHosts: []string{httpfetch.HostOf(cfg.BaseURL)}})
	}
	if progress == nil {
		progress = func(int64, int64) {}
	}
	if err := os.MkdirAll(cfg.OutputDir, 0755); err != nil {
		return nil, fmt.Errorf("create output dir: %w", err)
	}
	if err := os.MkdirAll(cfg.TempDir, 0755); err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}
	// GeoTIFFs and conversions of this call live in their own directory, so
	// the cleanup never touches files in TempDir that other tools placed there.
	convertDir, err := os.MkdirTemp(cfg.TempDir, "download-*")
	if err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}
	defer os.RemoveAll(convertDir)

	// Load tile status manifest (land vs ocean knowledge from previous downloads)
	manifest := LoadTileStatus(cfg.OutputDir)
	defer manifest.Save() // persist any new discoveries

	results := make([]CellResult, len(cells))
	var missing []int
	for i, c := range cells {
		results[i] = CellResult{Cell: c}
		hgtPath := filepath.Join(cfg.OutputDir, c.FileName())
		if info, err := os.Stat(hgtPath); err == nil {
			results[i].Outcome, results[i].Bytes = CellSkipped, info.Size()
			manifest.Set(c.FileName(), tileStatusLand) // retroactively mark existing tiles as land
			continue
		}
		if status, ok := manifest.Get(c.FileName()); ok && status == tileStatusOcean {
			results[i].Outcome = CellNoData // known ocean tile — skip without HTTP request
			continue
		}
		results[i].Outcome, results[i].Err = CellFailed, context.Canceled
		missing = append(missing, i)
	}
	if len(missing) == 0 {
		return results, nil
	}

	if !cfg.SkipDiskCheck {
		requiredBytes := int64(len(missing)) * minFreeBytesPerCell
		var stat syscall.Statfs_t
		if err := syscall.Statfs(cfg.OutputDir, &stat); err == nil {
			freeBytes := int64(stat.Bavail) * int64(stat.Bsize)
			if freeBytes < requiredBytes {
				return nil, fmt.Errorf(
					"insufficient disk space: %d MB free, %d MB needed for %d tiles",
					freeBytes/1024/1024, requiredBytes/1024/1024, len(missing))
			}
		}
	}

	var completed atomic.Int64
	total := int64(len(missing))
	var g errgroup.Group
	g.SetLimit(4)
	for _, idx := range missing {
		g.Go(func() error {
			if err := ctx.Err(); err != nil {
				results[idx].Err = err
				return nil
			}
			results[idx] = downloadCell(ctx, cfg, convertDir, manifest, cells[idx])
			progress(completed.Add(1), total)
			return nil
		})
	}
	_ = g.Wait()
	if err := ctx.Err(); err != nil {
		return results, err
	}
	return results, nil
}

func downloadCell(ctx context.Context, cfg DEMSourceConfig, convertDir string, manifest *TileStatus, c HGTCell) CellResult {
	res := CellResult{Cell: c}
	hgtPath := filepath.Join(cfg.OutputDir, c.FileName())
	tmpHGT := filepath.Join(convertDir, c.FileName())
	tifPath := filepath.Join(convertDir, fmt.Sprintf("Copernicus_DSM_COG_10_%s.tif", tileAWSName(c)))
	url := CopernicusURL(cfg.BaseURL, c)
	defer os.Remove(tifPath)

	// Download GeoTIFF
	err := downloadFile(ctx, cfg.Client, url, tifPath)
	if err != nil && !isHTTPNotFound(err) && ctx.Err() == nil {
		// Retry once for transient errors
		slog.Debug("dem download: retrying", "cell", c.FileName(), "error", err)
		err = downloadFile(ctx, cfg.Client, url, tifPath)
	}
	if err != nil {
		if isHTTPNotFound(err) {
			// Ocean tile — expected for coastal/island regions
			manifest.Set(c.FileName(), tileStatusOcean) // persist for future runs
			slog.Debug("dem download: ocean tile skipped", "cell", c.FileName())
			res.Outcome = CellNoData
			return res
		}
		slog.Warn("dem download: failed", "cell", c.FileName(), "error", err)
		res.Outcome, res.Err = CellFailed, err
		return res
	}

	// Convert GeoTIFF → SRTMHGT. The driver derives the cell from the file
	// name, so the temporary output keeps the final name in its own directory.
	var stderr bytes.Buffer
	cmd := extproc.Command(ctx, "gdal_translate",
		"-of", "SRTMHGT",
		"-outsize", "3601", "3601",
		"-r", "bilinear",
		"-q",
		tifPath, tmpHGT)
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		os.Remove(tmpHGT)
		os.Remove(tmpHGT + ".aux.xml")
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 500 {
			msg = msg[len(msg)-500:]
		}
		slog.Warn("dem download: gdal_translate failed", "cell", c.FileName(), "error", err, "stderr", msg)
		res.Outcome, res.Err = CellFailed, fmt.Errorf("gdal_translate: %w: %s", err, msg)
		return res
	}
	info, err := os.Stat(tmpHGT)
	if err == nil {
		err = os.Rename(tmpHGT, hgtPath)
	}
	if err != nil {
		os.Remove(tmpHGT)
		os.Remove(tmpHGT + ".aux.xml")
		res.Outcome, res.Err = CellFailed, fmt.Errorf("move converted cell: %w", err)
		return res
	}
	// The sidecar is optional; it follows the HGT file when present.
	if _, err := os.Stat(tmpHGT + ".aux.xml"); err == nil {
		_ = os.Rename(tmpHGT+".aux.xml", hgtPath+".aux.xml")
	}
	manifest.Set(c.FileName(), tileStatusLand) // persist: this tile exists
	res.Outcome, res.Bytes = CellDownloaded, info.Size()
	return res
}

// tileAWSName formats a cell for the Copernicus S3 key (with _00 suffix).
func tileAWSName(c HGTCell) string {
	latPrefix := "N"
	latAbs := c.Lat
	if c.Lat < 0 {
		latPrefix = "S"
		latAbs = -c.Lat
	}
	lonPrefix := "E"
	lonAbs := c.Lon
	if c.Lon < 0 {
		lonPrefix = "W"
		lonAbs = -c.Lon
	}
	return fmt.Sprintf("%s%02d_00_%s%03d_00_DEM", latPrefix, latAbs, lonPrefix, lonAbs)
}

// downloadFile downloads a URL to a local path through client.
func downloadFile(ctx context.Context, client *httpfetch.Client, url, dest string) error {
	f, err := os.Create(dest)
	if err != nil {
		return err
	}
	if _, err := client.Download(ctx, url, f, nil); err != nil {
		f.Close()
		os.Remove(dest)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(dest)
		return err
	}
	return f.Close()
}

// isHTTPNotFound returns true only for 404 (tile does not exist on server).
// 403 is NOT treated as "not found" — it could be transient (rate-limiting, auth).
func isHTTPNotFound(err error) bool {
	se, ok := errors.AsType[*httpfetch.StatusError](err)
	return ok && se.StatusCode == http.StatusNotFound
}

// RegionDEMStatus describes DEM coverage for one region.
type RegionDEMStatus struct {
	ID           string `json:"id"`
	Label        string `json:"label"`
	TilesNeeded  int    `json:"tiles_needed"`
	TilesPresent int    `json:"tiles_present"`
	Complete     bool   `json:"complete"`
}
