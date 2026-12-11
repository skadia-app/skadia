package garmin

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	sporttax "github.com/skadia-app/skadia/services/api/internal/sport"
)

// GarminCourse represents a single course from the Garmin Connect export JSON.
type GarminCourse struct {
	CourseID      int64            `json:"courseId"`
	CourseName    string           `json:"courseName"`
	CourseType    string           `json:"courseType"` // "hiking", "mountain_biking", "road_cycling", etc.
	ElevationGain float64          `json:"elevationGainMeter"`
	ElevationLoss float64          `json:"elevationLossMeter"`
	GeoPoints     []GarminGeoPoint `json:"geoPoints"`
}

// GarminGeoPoint is a single geographic point in a Garmin course.
type GarminGeoPoint struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	Elevation float64 `json:"elevation"`
}

// CoursesImporter imports planned routes from Garmin DI-Connect-Routing export.
type CoursesImporter struct{}

func (i *CoursesImporter) Name() string        { return "courses" }
func (i *CoursesImporter) Description() string { return "Geplante Routen/Courses" }
func (i *CoursesImporter) Priority() int       { return 50 }

func (i *CoursesImporter) Detect(src ExportSource) (bool, int, error) {
	files, err := src.FindFiles("DI-Connect-Routing/*_courses_*.json")
	if err != nil {
		return false, 0, err
	}
	if len(files) == 0 {
		return false, 0, nil
	}
	total := 0
	for _, f := range files {
		var courses []GarminCourse
		if err := src.ReadJSON(f, &courses); err == nil {
			total += len(courses)
		}
	}
	return true, total, nil
}

func (i *CoursesImporter) Import(ctx context.Context, p ImportParams) (*ImportResult, error) {
	files, err := p.Source.FindFiles("DI-Connect-Routing/*_courses_*.json")
	if err != nil {
		return nil, fmt.Errorf("courses: find files: %w", err)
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

	for _, f := range files {
		var courses []GarminCourse
		if err := p.Source.ReadJSON(f, &courses); err != nil {
			slog.Warn("garmin courses: cannot read file", "file", f, "error", err)
			result.Errors = append(result.Errors, "read "+f+": "+err.Error())
			continue
		}

		total := len(courses)
		for idx, course := range courses {
			if ctx.Err() != nil {
				break
			}

			if p.OnProgress != nil {
				p.OnProgress(idx+1, total, "courses: "+course.CourseName)
			}

			tracker := p.DB.NewImportTracker(ctx, p.UserID, "garmin", course.CourseName, nil, batchIDPtr, model.ImportTypeRoute)
			tracker.Processing(ctx)

			geojson := geoPointsToGeoJSON(course.GeoPoints)
			if geojson == "" {
				slog.Warn("garmin courses: skipping course with < 2 points", "name", course.CourseName)
				result.Skipped++
				tracker.Skipped(ctx, "no_geometry", nil)
				continue
			}

			distM := courseCalculateDistance(course.GeoPoints)

			// Use courseId for dedup; fallback to name if 0
			sourceID := strconv.FormatInt(course.CourseID, 10)
			if course.CourseID == 0 {
				sourceID = course.CourseName
			}
			platform := "garmin"

			dup, err := importer.CheckRouteDuplicate(
				ctx, p.DB, p.UserID,
				platform, sourceID,
				geojson, distM,
				settings.RouteDuplicateHausdorffM,
				settings.RouteDuplicateLengthDiffKm,
			)
			if err != nil {
				slog.Warn("garmin courses: dup check failed", "name", course.CourseName, "error", err)
				result.Errors = append(result.Errors, "dup check "+course.CourseName+": "+err.Error())
				tracker.Error(ctx, err)
				continue
			}
			if dup != nil {
				result.Skipped++
				tracker.Skipped(ctx, "duplicate", nil)
				continue
			}

			sportType, subType, modifierPatch := garminCourseTypeToSport(course.CourseType)
			sourcePlatform := platform
			sid := sourceID
			elevGain := course.ElevationGain
			elevLoss := course.ElevationLoss
			d := distM

			_, err = p.DB.CreateRouteFromImport(ctx, p.UserID, &model.RouteImportData{
				Name:               course.CourseName,
				SportType:          sportType,
				SubType:            subType,
				IsElectric:         modifierPatch.IsElectric != nil && *modifierPatch.IsElectric,
				Profile:            "outdoor",
				GeometryGeoJSON:    geojson,
				WaypointsJSON:      "[]",
				SegmentsJSON:       "[]",
				TotalDistanceM:     &d,
				TotalElevationGain: &elevGain,
				TotalElevationLoss: &elevLoss,
				SourcePlatform:     &sourcePlatform,
				SourceID:           &sid,
			})
			if err != nil {
				slog.Warn("garmin courses: create route failed", "name", course.CourseName, "error", err)
				result.Errors = append(result.Errors, "create "+course.CourseName+": "+err.Error())
				tracker.Error(ctx, err)
				continue
			}
			tracker.Completed(ctx, "")
			result.Imported++
		}
	}

	slog.Info("garmin courses import done",
		"imported", result.Imported,
		"skipped", result.Skipped,
		"errors", len(result.Errors),
	)
	return result, nil
}

// garminCourseTypeToSport maps Garmin courseType strings to Skadia route sport tuples.
func garminCourseTypeToSport(courseType string) (string, *string, sporttax.ModifierPatch) {
	result, err := sporttax.ResolveSport(sporttax.ResolveInput{
		Source:   sporttax.SourceGarminCourse,
		RawSport: strings.ToLower(strings.TrimSpace(courseType)),
	})
	if err != nil || !result.Resolved {
		return "unknown", nil, sporttax.ModifierPatch{}
	}
	sportType, subType := sporttax.RouteImportTuple(result.Tuple, "unknown")
	return sportType, subType, result.Patch
}

// geoPointsToGeoJSON converts Garmin GeoPoints to a GeoJSON LineString string.
// Returns empty string if fewer than 2 points.
func geoPointsToGeoJSON(pts []GarminGeoPoint) string {
	if len(pts) < 2 {
		return ""
	}
	coords := make([]any, 0, len(pts))
	for _, p := range pts {
		coords = append(coords, []float64{p.Longitude, p.Latitude, p.Elevation})
	}
	b, err := json.Marshal(map[string]any{
		"type":        "LineString",
		"coordinates": coords,
	})
	if err != nil {
		return ""
	}
	return string(b)
}

// courseCalculateDistance computes the total distance of a course in meters using Haversine.
func courseCalculateDistance(pts []GarminGeoPoint) float64 {
	if len(pts) < 2 {
		return 0
	}
	ls := geo.LineStringFromLatLng(pts, func(p GarminGeoPoint) (float64, float64) {
		return p.Latitude, p.Longitude
	})
	return geo.Length(ls)
}
