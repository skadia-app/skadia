package osm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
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

// BRouterTileForCell returns the 5x5 degree tile that contains the 1x1 degree
// cell with the south-west corner (lon, lat).
func BRouterTileForCell(lon, lat int) string {
	corner := func(v int) int { return int(math.Floor(float64(v)/5)) * 5 }
	return formatBRouterTileID(corner(lon), corner(lat))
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

var brouterTileRe = regexp.MustCompile(`^([EW])(\d{1,3})_([NS])(\d{1,2})$`)

// ParseBRouterTileID returns the south-west corner of the tile id. Only the
// names formatBRouterTileID gives the tiles of the 5° grid are accepted (no
// "W0_N45", "E05_N45" or "E7_N45").
func ParseBRouterTileID(id string) (lon, lat int, ok bool) {
	m := brouterTileRe.FindStringSubmatch(id)
	if m == nil {
		return 0, 0, false
	}
	lon, _ = strconv.Atoi(m[2]) // digits only: cannot fail
	lat, _ = strconv.Atoi(m[4])
	if m[1] == "W" {
		lon = -lon
	}
	if m[3] == "S" {
		lat = -lat
	}
	if lon < -180 || lon > 175 || lat < -90 || lat > 85 || lon%5 != 0 || lat%5 != 0 || formatBRouterTileID(lon, lat) != id {
		return 0, 0, false
	}
	return lon, lat, true
}

// segmentFileTile returns the tile of a segment file name. The router opens
// no other names, so a file that only ends in .rd5 is not a segment.
func segmentFileTile(name string) (string, bool) {
	tile, ok := strings.CutSuffix(name, ".rd5")
	if !ok {
		return "", false
	}
	_, _, ok = ParseBRouterTileID(tile)
	return tile, ok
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
	// CellNotModified: a present file was checked with a conditional
	// request and the server still has the same version.
	CellNotModified CellOutcome = "not_modified"
)

// SegmentOutcome is the outcome of one segment cell.
type SegmentOutcome struct {
	Tile    string
	Outcome CellOutcome
	// Bytes is the size of the file written (downloaded) or found (skipped,
	// not modified, or retained after an upstream 404/410).
	Bytes int64
	// Validator is the server's validator of the file: of the response for
	// CellDownloaded, the confirmed one for CellNotModified (zero when the
	// server sent none).
	Validator httpfetch.Validator
	// ExistingInvalid means a retained local file failed validation. It is
	// false after a successful replacement and never means an absent cell.
	ExistingInvalid bool
	// KnownMissing is set only when Stat confirms that the local file is
	// absent. A failure before inspecting files must not imply absence.
	KnownMissing bool
	// Changed means that another writer changed the segment during the
	// download, which was dropped (ErrSegmentChanged): CellSkipped with the
	// size of a segment the router can read now, else CellFailed.
	Changed bool
	// Err is set for CellFailed.
	Err error
}

// SegmentDownloadOptions configures DownloadSegments. Zero values take the
// defaults.
type SegmentDownloadOptions struct {
	// ProfilesDir holds the lookups.dat the router uses. Required: a
	// downloaded file whose format version differs from its lookup version
	// is refused (CellFailed with a *SegmentVersionError) and a present
	// file stays in place.
	ProfilesDir string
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
	// Check names present tiles to ask the server about with a conditional
	// request, each with the validator stored for it. A zero validator
	// sends the file's modification time as If-Modified-Since. The server
	// answers "not modified" (CellNotModified, the file stays) or sends the
	// new file, which replaces the old one atomically. Tiles not named here
	// are skipped when present.
	Check map[string]httpfetch.Validator
	// Replace downloads every tile again, also present ones, without a
	// condition; the new file replaces the old one atomically.
	Replace bool
}

// minSegmentBytesWithoutLength is the smallest file accepted when the server
// sent no Content-Length. Valid segments of sparse cells have a few kB; a
// response with a length is checked against that length only.
const minSegmentBytesWithoutLength = 1024

// DownloadSegments downloads the segment files of tiles into outputDir and
// returns one outcome per tile, in the order of tiles. Present files are
// skipped unless opts.Check or opts.Replace asks for them. A cell the server
// does not have (404/410) is CellNoData (a present file is left in place);
// every other problem is CellFailed with the error, and the other cells
// continue. A present file is replaced only by a complete download whose
// format version matches the lookup version of opts.ProfilesDir. A present
// file the router cannot read is downloaded again without a condition, also
// when it would be skipped; when a file of another version comes or the
// download fails, it stays and the cell fails, and when the server has no
// file for the cell, it stays but remains CellFailed rather than CellNoData.
//
// The returned error is set only when the run as a whole stopped: the lookup
// version cannot be read, the output directory cannot be created, or ctx
// ended. In the latter case the outcomes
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
	lookupVersion, err := ReadLookupVersion(opts.ProfilesDir)
	if err != nil {
		return nil, fmt.Errorf("brouter lookup version: %w", err)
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
			outcomes[i] = downloadSegmentCell(ctx, opts, lookupVersion, tileID, outputDir)
			finish()
			return nil
		})
	}
	_ = g.Wait()

	counts := map[CellOutcome]int{}
	for _, o := range outcomes {
		counts[o.Outcome]++
	}
	slog.Info("brouter download: complete", "downloaded", counts[CellDownloaded], "skipped", counts[CellSkipped],
		"not_modified", counts[CellNotModified], "no_data", counts[CellNoData], "failed", counts[CellFailed], "total", total)
	if err := ctx.Err(); err != nil {
		return outcomes, err
	}
	return outcomes, nil
}

func downloadSegmentCell(ctx context.Context, opts SegmentDownloadOptions, lookupVersion int, tileID, outputDir string) SegmentOutcome {
	out := SegmentOutcome{Tile: tileID}
	outPath := filepath.Join(outputDir, tileID+".rd5")
	var cond httpfetch.Validator
	var existingErr error
	// What the decision below sees; the download is installed only while
	// the segment is still that one.
	before, err := statSegment(outPath)
	if err != nil {
		out.Outcome, out.Err = CellFailed, err
		return out
	}
	info, statErr := os.Stat(outPath)
	switch {
	case statErr == nil:
		out.Bytes = info.Size()
		existingErr = CheckSegmentFile(outPath, lookupVersion)
		out.ExistingInvalid = existingErr != nil
		if _, _, err := OtherSegmentVersion(outPath, lookupVersion); err != nil {
			// The file may be fine, so it would not be replaced.
			out.Outcome, out.Err = CellFailed, err
			return out
		}
		if !opts.Replace && existingErr == nil {
			v, check := opts.Check[tileID]
			if !check {
				out.Outcome = CellSkipped
				return out
			}
			if v.IsZero() {
				v.LastModified = info.ModTime().UTC().Format(http.TimeFormat)
			}
			cond = v
		}
	case errors.Is(statErr, os.ErrNotExist):
		out.KnownMissing = true
	default:
		out.Outcome, out.Err = CellFailed, statErr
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
		n, v, notModified, err := downloadSegmentFile(ctx, opts.Client, url, outPath, before, cond, lookupVersion)
		if errors.Is(err, ErrSegmentChanged) {
			return changedSegmentOutcome(out, outPath, lookupVersion)
		}
		if err == nil {
			if notModified {
				out.Outcome, out.Validator = CellNotModified, v
				return out
			}
			out.Outcome, out.Bytes, out.Validator = CellDownloaded, n, v
			out.ExistingInvalid = false
			return out
		}
		if httpfetch.IsNotFound(err) {
			if existingErr != nil {
				out.Outcome, out.Err = CellFailed, existingErr
			} else {
				out.Outcome = CellNoData
			}
			return out
		}
		lastErr = err
		var verr *SegmentVersionError
		if ctx.Err() != nil || errors.As(err, &verr) {
			break // another attempt gets the same file
		}
	}
	slog.Warn("brouter download: tile failed", "tile", tileID, "error", lastErr)
	out.Outcome, out.Err = CellFailed, lastErr
	return out
}

// changedSegmentOutcome is the outcome of a tile whose segment another writer
// changed during the download, which was therefore dropped: a segment the
// router can read now counts as found on disk (CellSkipped), anything else
// fails with ErrSegmentChanged.
func changedSegmentOutcome(out SegmentOutcome, outPath string, lookupVersion int) SegmentOutcome {
	out.KnownMissing, out.ExistingInvalid, out.Changed = false, false, true
	if size, ok := readableSegment(outPath, lookupVersion); ok {
		out.Outcome, out.Bytes = CellSkipped, size
		return out
	}
	fi, err := os.Stat(outPath)
	if err == nil {
		out.Bytes, out.ExistingInvalid = fi.Size(), true
	} else if errors.Is(err, fs.ErrNotExist) {
		out.Bytes, out.KnownMissing = 0, true
	}
	out.Outcome, out.Err = CellFailed, ErrSegmentChanged
	return out
}

// downloadSegmentFile writes url to outPath through a temp file and a rename.
// With a non-zero cond the request is conditional; notModified reports that
// the server confirmed cond (nothing is written). A file whose format version
// differs from lookupVersion is refused after its header, before anything is
// written. It returns the bytes written and the validator of the response.
func downloadSegmentFile(ctx context.Context, client *httpfetch.Client, url, outPath string, before segmentState,
	cond httpfetch.Validator, lookupVersion int) (written int64, v httpfetch.Validator, notModified bool, err error) {
	res, err := client.GetIfChanged(ctx, url, cond)
	if err != nil {
		return 0, v, false, err
	}
	if res.NotModified {
		return 0, res.Validator, true, nil
	}
	resp := res.Response
	defer resp.Body.Close()

	header, version, err := readSegmentHeader(resp.Body)
	if err != nil {
		return 0, v, false, fmt.Errorf("%w: %s", err, url)
	}
	if resp.ContentLength >= 0 {
		if err := checkSegmentLength(header, resp.ContentLength); err != nil {
			return 0, v, false, err
		}
	}
	if version != lookupVersion {
		return 0, v, false, &SegmentVersionError{Got: version, Want: lookupVersion}
	}

	// A name of its own: the brouter-segments command may download the same
	// tile while a geodata run does.
	f, err := os.CreateTemp(filepath.Dir(outPath), strings.TrimSuffix(filepath.Base(outPath), ".rd5")+".*.rd5.tmp")
	if err != nil {
		return 0, v, false, err
	}
	tmpPath := f.Name()
	// The router runs as another user than the API.
	if err = f.Chmod(0o644); err == nil {
		written, err = io.Copy(f, io.MultiReader(bytes.NewReader(header), resp.Body))
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(tmpPath)
		return 0, v, false, err
	}
	// Verify completeness: a partial download (proxy timeout, connection
	// reset) would leave a truncated file the router cannot read.
	if resp.ContentLength >= 0 && written != resp.ContentLength {
		os.Remove(tmpPath)
		return 0, v, false, fmt.Errorf("incomplete download: got %d bytes, expected %d: %s", written, resp.ContentLength, url)
	}
	if resp.ContentLength < 0 && written < minSegmentBytesWithoutLength {
		os.Remove(tmpPath)
		return 0, v, false, fmt.Errorf("download too small (%d bytes) and no length announced: %s", written, url)
	}
	if err := checkSegmentLength(header, written); err != nil {
		os.Remove(tmpPath)
		return 0, v, false, err
	}
	if err := installSegmentFile(ctx, tmpPath, outPath, before); err != nil {
		os.Remove(tmpPath)
		return 0, v, false, err
	}
	return written, res.Validator, false, nil
}
