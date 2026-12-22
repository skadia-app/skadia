package strava

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	sporttax "github.com/skadia-app/skadia/services/api/internal/sport"
)

// RoutesImporter imports planned routes from a Strava export (routes.csv + routes/*.gpx).
type RoutesImporter struct{}

func (i *RoutesImporter) Name() string        { return "routes" }
func (i *RoutesImporter) Description() string { return "Geplante Routen" }
func (i *RoutesImporter) Priority() int       { return 50 }

func (i *RoutesImporter) Detect(src ExportSource) (bool, int, error) {
	if !src.Exists("routes.csv") {
		return false, 0, nil
	}
	rows, err := src.ReadCSV("routes.csv")
	if err != nil {
		return false, 0, err
	}
	if len(rows) <= 1 {
		return false, 0, nil // header only, no routes
	}
	return true, len(rows) - 1, nil
}

func (i *RoutesImporter) Import(ctx context.Context, p ImportParams) (*ImportResult, error) {
	rows, err := p.Source.ReadCSV("routes.csv")
	if err != nil {
		return nil, fmt.Errorf("routes: read csv: %w", err)
	}
	if len(rows) <= 1 {
		return &ImportResult{}, nil
	}

	// Build column index map from header row (case-insensitive, trimmed).
	header := rows[0]
	colIdx := make(map[string]int, len(header))
	for j, h := range header {
		colIdx[strings.ToLower(strings.TrimSpace(h))] = j
	}

	settings, err := p.DB.GetEnrichmentSettings(ctx, p.UserID)
	if err != nil {
		settings = &model.EnrichmentSettings{
			RouteDuplicateHausdorffM:   100.0,
			RouteDuplicateLengthDiffKm: 2.0,
			EnableValueAutoCorrection:  true,
		}
	}

	var batchIDPtr *string
	if p.JobID != "" {
		batchIDPtr = &p.JobID
	}

	result := &ImportResult{}
	total := len(rows) - 1

	for idx, row := range rows[1:] {
		if ctx.Err() != nil {
			break
		}
		if p.OnProgress != nil {
			p.OnProgress(idx+1, total, fmt.Sprintf("routes: %d/%d", idx+1, total))
		}
		if len(row) == 0 {
			continue
		}

		name := stravaCSVField(row, colIdx, routeNameColumns...)
		routeID := stravaCSVField(row, colIdx, "route id", "routenid", "id")
		gpxFile := stravaCSVField(row, colIdx, routeFileColumns...)
		csvSport := stravaCSVField(row, colIdx, "sport type", "sportart", "type", "activity type")
		sportType, subType, isElectric := stravaRouteTypeToSport(csvSport)

		if name == "" || gpxFile == "" {
			result.Skipped++
			continue
		}

		tracker := p.DB.NewImportTracker(ctx, p.UserID, "strava", "", nil, batchIDPtr, model.ImportTypeRoute)
		tracker.Processing(ctx)

		gpxPath := gpxFile
		if !strings.HasPrefix(gpxPath, "routes/") {
			gpxPath = "routes/" + gpxPath
		}
		if !strings.HasSuffix(strings.ToLower(gpxPath), ".gpx") {
			gpxPath += ".gpx"
		}
		gpxBytes, err := p.Source.ReadFile(gpxPath)
		if err != nil {
			reason := importutil.SafeErrorReason(err)
			result.Errors = append(result.Errors, fmt.Sprintf("route row %d (gpx): %s", idx+1, reason))
			tracker.Error(ctx, errors.New(reason))
			continue
		}

		geojson, distM, elevGain, elevLoss, err := importer.GPXToGeoJSON(gpxBytes)
		if err != nil || geojson == "" {
			reason := importutil.SafeErrorReason(err)
			if reason == "" {
				reason = "invalid format"
			}
			result.Errors = append(result.Errors, fmt.Sprintf("route row %d (gpx): %s", idx+1, reason))
			tracker.Error(ctx, errors.New(reason))
			continue
		}

		sourceID := routeID
		if sourceID == "" {
			sourceID = name
		}
		const platform = "strava"

		dup, err := importer.CheckRouteDuplicate(
			ctx, p.DB, p.UserID,
			platform, sourceID,
			geojson, distM,
			settings.RouteDuplicateHausdorffM,
			settings.RouteDuplicateLengthDiffKm,
		)
		if err != nil {
			reason := importutil.SafeErrorReason(err)
			result.Errors = append(result.Errors, fmt.Sprintf("route row %d: %s", idx+1, reason))
			tracker.Error(ctx, errors.New(reason))
			continue
		}
		if dup != nil {
			result.Skipped++
			tracker.Skipped(ctx, "duplicate", nil)
			continue
		}

		sourcePlatform := platform
		sid := sourceID
		d := distM
		eg := elevGain
		el := elevLoss

		_, err = p.DB.CreateRouteFromImport(ctx, p.UserID, &model.RouteImportData{
			Name:               name,
			SportType:          sportType,
			SubType:            subType,
			IsElectric:         isElectric,
			Profile:            "outdoor",
			GeometryGeoJSON:    geojson,
			WaypointsJSON:      "[]",
			SegmentsJSON:       "[]",
			TotalDistanceM:     &d,
			TotalElevationGain: &eg,
			TotalElevationLoss: &el,
			SourcePlatform:     &sourcePlatform,
			SourceID:           &sid,
		})
		if err != nil {
			reason := importutil.SafeErrorReason(err)
			result.Errors = append(result.Errors, fmt.Sprintf("route row %d: %s", idx+1, reason))
			tracker.Error(ctx, errors.New(reason))
			continue
		}
		tracker.Completed(ctx, "")
		result.Imported++
	}

	return result, nil
}

var (
	routeNameColumns = []string{"route name", "routenname", "name"}
	routeFileColumns = []string{"filename", "routendateiname", "route filename", "gpx filename"}
)

// stravaCSVField looks up a field value by trying multiple lowercased header name candidates.
func stravaCSVField(row []string, colIdx map[string]int, candidates ...string) string {
	for _, c := range candidates {
		if idx, ok := colIdx[c]; ok && idx < len(row) {
			return strings.TrimSpace(row[idx])
		}
	}
	return ""
}

// stravaRouteTypeToSport maps Strava CSV sport/type values to Skadia route sport tuples.
func stravaRouteTypeToSport(t string) (string, *string, bool) {
	result, err := sporttax.ResolveSport(sporttax.ResolveInput{
		Source:   sporttax.SourceStravaRoute,
		RawSport: strings.ToLower(strings.TrimSpace(t)),
	})
	if err != nil || !result.Resolved {
		return "unknown", nil, false
	}
	sportType, subType := sporttax.RouteImportTuple(result.Tuple, "unknown")
	modifiers := sporttax.ApplyModifierPatch(sporttax.ModifierValues{}, result.Patch)
	return sportType, subType, modifiers.IsElectric
}
