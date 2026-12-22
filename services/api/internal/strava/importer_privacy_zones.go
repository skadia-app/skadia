package strava

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// PrivacyZonesImporter reads privacy_zones.csv from a Strava export.
//
// The importer maps both English and German exports to these columns:
//
//	Adresse, Radius, Breitengrad & Längengrad
//
// The "Breitengrad & Längengrad" column contains both lat and lng as a single
// comma-separated value inside one CSV field, e.g. "47.000000, 11.000000".
// The "Radius" column contains values like "0,40 Kilometer" or "1,00 Kilometer".
type PrivacyZonesImporter struct{}

func (p *PrivacyZonesImporter) Name() string { return "privacy_zones" }
func (p *PrivacyZonesImporter) Description() string {
	return "Privatsphären-Zonen (Adresse, Radius)"
}
func (p *PrivacyZonesImporter) Priority() int { return 25 }

var errPrivacyZonesUnreadable = errors.New("privacy zones not recognized")

func (p *PrivacyZonesImporter) Detect(src ExportSource) (bool, int, error) {
	zones, err := readPrivacyZones(src)
	if errors.Is(err, fs.ErrNotExist) {
		return false, 0, nil
	}
	// A broken export must remain selectable so the job can explain why it stopped.
	return len(zones) > 0 || err != nil, len(zones), err
}

func (p *PrivacyZonesImporter) DetectForRun(src ExportSource, modules []string) (bool, error) {
	explicit := slices.Contains(modules, p.Name())
	if len(modules) != 0 && !explicit && !slices.Contains(modules, "activities") {
		return false, nil
	}
	zones, err := readPrivacyZones(src)
	if errors.Is(err, fs.ErrNotExist) && !explicit {
		return false, nil
	}
	if err != nil {
		return false, errPrivacyZonesUnreadable
	}
	return (explicit || len(modules) == 0) && len(zones) > 0, nil
}

func privacyZoneHeader(row []string) map[string]int {
	hdr := make(map[string]int, 3)
	for i, col := range row {
		col = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(col), "\ufeff"))
		switch {
		case strings.EqualFold(col, "Address"), strings.EqualFold(col, csvColumnAliases["Address"]):
			col = "Adresse"
		case strings.EqualFold(col, "Radius"):
			col = "Radius"
		case strings.EqualFold(col, "Latitude & Longitude"), strings.EqualFold(col, csvColumnAliases["Latitude & Longitude"]):
			col = "Breitengrad & Längengrad"
		default:
			continue
		}
		if _, duplicate := hdr[col]; duplicate {
			return nil
		}
		hdr[col] = i
	}
	if len(hdr) != 3 {
		return nil
	}
	return hdr
}

const PrivacyZonesFile = "privacy_zones.csv"

func readPrivacyZones(src ExportSource) ([]model.PrivacyZone, error) {
	const path = PrivacyZonesFile
	// Treat case variants the same way for local and archived exports.
	entries, err := src.FindFiles("*")
	if err != nil {
		return nil, errPrivacyZonesUnreadable
	}
	for _, name := range entries {
		if name != path && strings.EqualFold(name, path) {
			return nil, errPrivacyZonesUnreadable
		}
	}
	// Limit memory needed for parsing the entire file before any insert.
	const maxZoneBytes = 4 << 20
	// Only absence at lookup time is optional. Reject links (even dangling
	// ones), directories, special files and files lost between lookup and read.
	if source, ok := src.(interface {
		Lstat(string) (fs.FileInfo, error)
	}); ok {
		info, err := source.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fs.ErrNotExist
		}
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxZoneBytes {
			return nil, errPrivacyZonesUnreadable
		}
	}
	raw, err := src.ReadFile(path)
	if err != nil || len(raw) > maxZoneBytes || !utf8.Valid(raw) || slices.Contains(raw, byte(0)) {
		return nil, errPrivacyZonesUnreadable
	}
	// Unlike other exports, a malformed quoted field must never swallow
	// another row. Use strict quoting and require equal record widths.
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(raw), "\ufeff")))
	r.TrimLeadingSpace = true
	rows, err := r.ReadAll()
	if err != nil || len(rows) == 0 {
		return nil, errPrivacyZonesUnreadable
	}
	hdr := privacyZoneHeader(rows[0])
	if hdr == nil {
		return nil, errPrivacyZonesUnreadable
	}
	zones := make([]model.PrivacyZone, 0, len(rows)-1)
	byName := make(map[string]model.PrivacyZone, len(rows)-1)
	for _, row := range rows[1:] {
		address := strings.TrimSpace(row[hdr["Adresse"]])
		radius := parseRadiusToMeters(row[hdr["Radius"]])
		a, b, _ := strings.Cut(row[hdr["Breitengrad & Längengrad"]], ",")
		lat, e1 := strconv.ParseFloat(strings.TrimSpace(a), 64)
		lng, e2 := strconv.ParseFloat(strings.TrimSpace(b), 64)
		if address == "" || radius <= 0 || e1 != nil || e2 != nil ||
			math.IsNaN(lat) || math.IsNaN(lng) || math.Abs(lat) > 90 || math.Abs(lng) > 180 {
			return nil, errPrivacyZonesUnreadable
		}
		zone := model.PrivacyZone{Name: address, Lat: lat, Lng: lng, RadiusM: radius}
		// Zones are stored by name, so a second circle would silently get lost.
		if same, seen := byName[address]; seen && (same.Lat != lat || same.Lng != lng || same.RadiusM != radius) {
			return nil, errPrivacyZonesUnreadable
		}
		byName[address] = zone
		zones = append(zones, zone)
	}
	return zones, nil
}

// zoneStoreError logs why the zones could not be stored or applied and stops the import.
func zoneStoreError(ctx context.Context, jobID, step string, err error) error {
	cause := errors.New("database error")
	switch {
	case errors.Is(err, context.Canceled):
		cause = context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		cause = context.DeadlineExceeded
	case ctx.Err() != nil:
		cause = ctx.Err()
	}
	if errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) {
		err = cause
	}
	slog.Error("strava privacy zones: database step failed", "job_id", jobID, "step", step, "reason", importutil.LogReason(err))
	return importutil.FatalError(cause)
}

func (p *PrivacyZonesImporter) Import(ctx context.Context, params ImportParams) (*ImportResult, error) {
	result := &ImportResult{}
	zones, err := readPrivacyZones(params.Source)
	if err != nil {
		return result, importutil.FatalError(errPrivacyZonesUnreadable)
	}
	if len(zones) == 0 {
		return result, nil
	}
	if params.OnProgress != nil {
		params.OnProgress(0, len(zones), p.Name())
	}
	created, err := params.DB.ImportPrivacyZones(ctx, params.UserID, zones)
	if err != nil {
		return result, zoneStoreError(ctx, params.JobID, "import", err)
	}
	result.Imported, result.Skipped = created, len(zones)-created
	// Wait for the same recomputation as manual creation. Retry it even when
	// all names exist, since a prior import may have failed after commit.
	if err := params.DB.RecomputeAllTrackPublic(ctx, params.UserID); err != nil {
		return result, zoneStoreError(ctx, params.JobID, "recompute", err)
	}
	if params.OnProgress != nil {
		params.OnProgress(len(zones), len(zones), fmt.Sprintf("privacy_zones: %d/%d", len(zones), len(zones)))
	}
	return result, nil
}

func parseRadiusToMeters(s string) int {
	parts := strings.Fields(strings.ToLower(s))
	if len(parts) < 1 || len(parts) > 2 {
		return 0
	}
	scale := 1000.0
	if len(parts) == 2 {
		switch parts[1] {
		case "mi", "mile", "miles", "meile", "meilen":
			scale = 1609.344
		case "km", "kilometer", "kilometers", "kilometre", "kilometres":
		case "m", "meter", "meters", "metre", "metres":
			scale = 1
		default:
			return 0
		}
	}
	v, err := strconv.ParseFloat(strings.ReplaceAll(parts[0], ",", "."), 64)
	if err != nil || math.IsNaN(v) || v <= 0 || v*scale > math.MaxInt32 {
		return 0
	}
	return int(math.Round(v * scale))
}
