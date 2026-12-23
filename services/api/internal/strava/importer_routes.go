package strava

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path"
	"slices"
	"strconv"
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
	if err := adoptNamedRoutes(ctx, p, rows[1:], colIdx); err != nil {
		return nil, fmt.Errorf("routes: %w", err)
	}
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
		routeID := stravaCSVField(row, colIdx, routeIDColumns...)
		gpxFile := stravaCSVField(row, colIdx, routeFileColumns...)
		csvSport := stravaCSVField(row, colIdx, "sport type", "sportart", "type", "activity type")
		sportType, subType, isElectric := stravaRouteTypeToSport(csvSport)

		if name == "" || gpxFile == "" {
			result.Skipped++
			continue
		}

		tracker := p.DB.NewImportTracker(ctx, p.UserID, "strava", "", nil, batchIDPtr, model.ImportTypeRoute)
		tracker.Processing(ctx)

		gpxPath := stravaRoutePath(gpxFile)
		gpxBytes, err := p.Source.ReadFile(gpxPath)
		if err != nil {
			reason := importutil.SafeErrorReason(err)
			result.Fail(importutil.FailedFileUnreadable, gpxPath, fmt.Sprintf("route row %d (gpx): %s", idx+1, reason))
			tracker.Error(ctx, errors.New(reason))
			continue
		}

		geojson, distM, elevGain, elevLoss, err := importer.GPXToGeoJSON(gpxBytes)
		if err != nil || geojson == "" {
			reason := importutil.SafeErrorReason(err)
			if reason == "" {
				reason = "invalid format"
			}
			result.Fail(importutil.FailedFileUnreadable, gpxPath, fmt.Sprintf("route row %d (gpx): %s", idx+1, reason))
			tracker.Error(ctx, errors.New(reason))
			continue
		}

		if sportType == "unknown" {
			sportType, subType, isElectric = stravaRouteGPXTypeToSport(importer.GPXType(gpxBytes))
		}

		const platform = "strava"
		sourceID := stravaRouteSourceID(routeID, gpxPath)

		dup, err := importer.CheckRouteDuplicate(
			ctx, p.DB, p.UserID,
			platform, sourceID,
			geojson, distM,
			settings.RouteDuplicateHausdorffM,
			settings.RouteDuplicateLengthDiffKm,
		)
		if err != nil {
			reason := importutil.SafeErrorReason(err)
			result.Fail(importutil.FailedEntryNotSaved, name, fmt.Sprintf("route row %d: %s", idx+1, reason))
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
			result.Fail(importutil.FailedEntryNotSaved, name, fmt.Sprintf("route row %d: %s", idx+1, reason))
			tracker.Error(ctx, errors.New(reason))
			continue
		}
		tracker.Completed(ctx, "")
		result.Imported++
		if sportType == "unknown" {
			importutil.AddReview(&result.Review, importutil.ReviewRouteSport, name)
		}
	}

	return result, nil
}

var (
	routeNameColumns = []string{"route name", "routenname", "name"}
	routeIDColumns   = []string{"route id", "routenid", "id"}
	routeFileColumns = []string{"filename", "routendateiname", "route filename", "gpx filename"}
)

// stravaCSVField returns the first value found under the lowercased header names.
func stravaCSVField(row []string, colIdx map[string]int, candidates ...string) string {
	for _, c := range candidates {
		if value := hdrVal(row, colIdx, c); value != "" {
			return value
		}
	}
	return ""
}

func stravaRoutePath(file string) string {
	if !strings.HasPrefix(file, "routes/") {
		file = "routes/" + file
	}
	if !strings.HasSuffix(strings.ToLower(file), ".gpx") {
		file += ".gpx"
	}
	return file
}

// adoptNamedRoutes gives routes that earlier versions identified by their name
// the identifier of the export. Another route can have taken over the name, so
// the course decides first. The name decides only about routes whose course is
// not in the export, because it has been edited on Strava, and only for a route
// in the same area.
func adoptNamedRoutes(ctx context.Context, p ImportParams, rows [][]string, colIdx map[string]int) error {
	const platform = "strava"
	type exported struct{ name, file, sourceID, geojson string }
	routes := make([]exported, 0, len(rows))
	nameRows := make(map[string]int, len(rows))
	for _, row := range rows {
		name := stravaCSVField(row, colIdx, routeNameColumns...)
		file := stravaCSVField(row, colIdx, routeFileColumns...)
		if name == "" || file == "" {
			continue
		}
		file = stravaRoutePath(file)
		id := stravaRouteSourceID(stravaCSVField(row, colIdx, routeIDColumns...), file)
		routes = append(routes, exported{name: name, file: file, sourceID: id})
		nameRows[name]++
	}
	for _, route := range routes {
		delete(nameRows, route.sourceID) // a name that looks like an identifier
	}
	named, err := p.DB.RouteSourcesAmong(ctx, p.UserID, platform, slices.Collect(maps.Keys(nameRows)))
	if err != nil {
		return err
	}
	open := len(named)
	adopt := func(route exported, names []string, sameCourse bool) {
		renamed, err := p.DB.RenameRouteSource(ctx, p.UserID, platform, names, route.sourceID, route.geojson, sameCourse)
		if err != nil {
			// The route may be imported a second time, but none gets lost.
			slog.Warn("strava routes: cannot update earlier route", "reason", importutil.LogReason(err))
		} else if renamed {
			open--
		}
	}
	var byName []exported
	for _, route := range routes {
		if open == 0 || ctx.Err() != nil {
			return nil
		}
		content, err := p.Source.ReadFile(route.file)
		if err != nil {
			continue // reported by the import of the route
		}
		if route.geojson, _, _, _, err = importer.GPXToGeoJSON(content); err != nil || route.geojson == "" {
			continue
		}
		adopt(route, named, true)
		if nameRows[route.name] == 1 && slices.Contains(named, route.name) {
			byName = append(byName, route)
		}
	}
	for _, route := range byName {
		adopt(route, []string{route.name}, false)
	}
	return nil
}

// stravaRouteSourceID identifies a route by its ID column or by its file, which
// is named after the ID. A name can change and several routes can share it.
func stravaRouteSourceID(routeID, gpxPath string) string {
	if routeID != "" {
		return routeID
	}
	base := path.Base(gpxPath)
	return strings.TrimSuffix(base, path.Ext(base))
}

// stravaRouteTypeToSport maps Strava CSV sport/type values to Skadia route sport tuples.
func stravaRouteTypeToSport(t string) (string, *string, bool) {
	return routeSport(t, sporttax.SourceStravaRoute)
}

// stravaRouteGPXTypeToSport maps the type of a route file. A number is left
// out, as its meaning depends on the program that wrote it.
func stravaRouteGPXTypeToSport(t string) (string, *string, bool) {
	if _, err := strconv.Atoi(t); err == nil {
		return "unknown", nil, false
	}
	return routeSport(t, sporttax.SourceGPXFile, sporttax.SourceStravaRoute)
}

// routeSport uses the first source that knows the type.
func routeSport(t string, sources ...sporttax.Source) (string, *string, bool) {
	for _, source := range sources {
		result, err := sporttax.ResolveSport(sporttax.ResolveInput{
			Source:   source,
			RawSport: strings.ToLower(strings.TrimSpace(t)),
		})
		if err != nil || !result.Resolved {
			continue
		}
		sportType, subType := sporttax.RouteImportTuple(result.Tuple, "unknown")
		modifiers := sporttax.ApplyModifierPatch(sporttax.ModifierValues{}, result.Patch)
		return sportType, subType, modifiers.IsElectric
	}
	return "unknown", nil, false
}
