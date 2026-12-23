package garmin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	sporttax "github.com/skadia-app/skadia/services/api/internal/sport"
)

var courseFilePatterns = []string{
	"DI_CONNECT/DI-Connect-Routing/*_courses_*.json",
	"DI-Connect-Routing/*_courses_*.json",
}

// GarminCourse represents a single course from the Garmin Connect export JSON.
type GarminCourse struct {
	CourseID      int64              `json:"courseId"`
	CourseName    string             `json:"courseName"`
	CourseType    string             `json:"courseType"` // "hiking", "mountain_biking", "road_biking", "road_cycling", etc.
	ElevationGain float64            `json:"elevationGainMeter"`
	ElevationLoss float64            `json:"elevationLossMeter"`
	GeoPoints     []GarminGeoPoint   `json:"geoPoints"`
	CoursePoints  garminCoursePoints `json:"coursePoints"`
}

// GarminGeoPoint is a single geographic point in a Garmin course.
type GarminGeoPoint struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	Elevation float64 `json:"elevation"`
}

// garminCoursePoints skips entries it cannot read. Markers are an addition and
// must not keep the course itself from being imported.
type garminCoursePoints []GarminCoursePoint

func (p *garminCoursePoints) UnmarshalJSON(data []byte) error {
	*p = nil
	var entries []json.RawMessage
	if json.Unmarshal(data, &entries) != nil {
		return nil
	}
	for _, entry := range entries {
		var point GarminCoursePoint
		if json.Unmarshal(entry, &point) == nil {
			*p = append(*p, point)
		}
	}
	return nil
}

// GarminCoursePoint represents a waypoint/marker along a Garmin Connect course.
// Export versions vary slightly in field naming: coordinates may use
// latitude/longitude or lat/lon, and name/type may sit at top level, inside an
// "information" object, or as a structured "type" object.
type GarminCoursePoint struct {
	Name            string   `json:"name"`
	PointName       string   `json:"pointName"`
	CoursePointType string   `json:"coursePointType"`
	Lat             *float64 `json:"lat"`
	Lon             *float64 `json:"lon"`
	Latitude        *float64 `json:"latitude"`
	Longitude       *float64 `json:"longitude"`
	Information     any      `json:"information"` // a label or an object with name and type
	Type            any      `json:"type"`        // a key or an object with a key
}

func (p GarminCoursePoint) coords() (lat, lon float64, ok bool) {
	latPtr := p.Latitude
	if latPtr == nil {
		latPtr = p.Lat
	}
	lonPtr := p.Longitude
	if lonPtr == nil {
		lonPtr = p.Lon
	}
	if latPtr == nil || lonPtr == nil {
		return 0, 0, false
	}
	lat, lon = *latPtr, *lonPtr
	if !activityutil.IsValidGPSCoord(lat, lon) {
		return 0, 0, false
	}
	return lat, lon, true
}

func (p GarminCoursePoint) label() string {
	return stringValue(p.Name, p.PointName, stringFromNested(p.Information, "name"))
}

func (p GarminCoursePoint) pointType() string {
	info, _ := p.Information.(map[string]any)
	return strings.ToLower(stringValue(p.CoursePointType, info["coursePointType"], stringFromNested(p.Type, "typeKey")))
}

func findCourseFiles(src ExportSource) ([]string, error) {
	var files []string
	for _, pattern := range courseFilePatterns {
		matches, err := src.FindFiles(pattern)
		if err != nil {
			return nil, err
		}
		files = append(files, matches...)
	}
	slices.Sort(files)
	return files, nil
}

// CoursesImporter imports planned routes from Garmin DI-Connect-Routing export.
type CoursesImporter struct{}

func (i *CoursesImporter) Name() string        { return "courses" }
func (i *CoursesImporter) Description() string { return "Geplante Routen/Courses" }
func (i *CoursesImporter) Priority() int       { return 50 }

func (i *CoursesImporter) Detect(src ExportSource) (bool, int, error) {
	files, err := findCourseFiles(src)
	if err != nil {
		return false, 0, err
	}
	if len(files) == 0 {
		return false, 0, nil
	}
	total, _ := countCourses(context.Background(), src, files)
	return true, total, nil
}

type courseFile struct {
	digest []byte
	err    error
}

// Count only complete files for the exact cross-file progress total.
func countCourses(ctx context.Context, src ExportSource, files []string) (int, []courseFile) {
	total := 0
	checked := make([]courseFile, len(files))
	for idx, name := range files {
		if ctx.Err() != nil {
			break
		}
		n := 0
		checked[idx].digest, checked[idx].err = readCourseFile(ctx, src, name, nil, func(GarminCourse) { n++ })
		if checked[idx].err == nil {
			total += n
		}
	}
	return total, checked
}

// The counting pass hashes the validated stream. During import, keep a
// private snapshot of one file at a time and verify it before any writes.
func readCourseFile(ctx context.Context, src ExportSource, name string, expected []byte, visit func(GarminCourse)) ([]byte, error) {
	f, err := importutil.OpenSourceFile(src, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > maxReadJSONBytes {
		return nil, errors.New("file too large")
	}
	hash := sha256.New()
	r := &io.LimitedReader{R: io.TeeReader(f, hash), N: maxReadJSONBytes + 1}
	if expected == nil {
		err = streamCourses(ctx, r, visit)
		return hash.Sum(nil), err
	}
	snapshot, err := os.CreateTemp("", "courses-*")
	if err != nil {
		return nil, err
	}
	// Unlink immediately where supported. A crash then leaves no export on disk.
	if err := os.Remove(snapshot.Name()); err != nil {
		defer os.Remove(snapshot.Name())
	}
	defer snapshot.Close()
	size, err := io.Copy(snapshot, r)
	if err != nil {
		return nil, err
	}
	if r.N == 0 {
		return nil, errors.New("file too large")
	}
	if !bytes.Equal(hash.Sum(nil), expected) {
		return nil, errors.New("file access failed")
	}
	return nil, streamCourses(ctx, &io.LimitedReader{R: io.NewSectionReader(snapshot, 0, size), N: size + 1}, visit)
}

// Decode one course at a time, retaining at most one course's geometry.
func streamCourses(ctx context.Context, r *io.LimitedReader, visit func(GarminCourse)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dec := json.NewDecoder(r)
	start, err := dec.Token()
	if err != nil {
		return err
	}
	// As with unmarshaling into a slice, null is an empty collection.
	if start != nil {
		if start != json.Delim('[') {
			return errors.New("unexpected JSON format")
		}
		for dec.More() {
			if err := ctx.Err(); err != nil {
				return err
			}
			var course GarminCourse
			if err := dec.Decode(&course); err != nil {
				return err
			}
			visit(course)
		}
		if _, err := dec.Token(); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	if r.N == 0 {
		return errors.New("file too large")
	}
	if err != io.EOF {
		return errors.New("invalid JSON")
	}
	return ctx.Err()
}

func (i *CoursesImporter) Import(ctx context.Context, p ImportParams) (*ImportResult, error) {
	files, err := findCourseFiles(p.Source)
	if err != nil {
		return nil, fmt.Errorf("courses: find files: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return nil, err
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

	current := 0
	total, checked := countCourses(ctx, p.Source, files)
	importCourse := func(course GarminCourse) {
		current++
		if p.OnProgress != nil {
			p.OnProgress(current, total, fmt.Sprintf("courses: %d/%d", current, total))
		}

		tracker := p.DB.NewImportTracker(ctx, p.UserID, "garmin", "", nil, batchIDPtr, model.ImportTypeRoute)
		tracker.Processing(ctx)

		geojson := geoPointsToGeoJSON(course.GeoPoints)
		if geojson == "" {
			slog.Warn("garmin courses: skipping course with < 2 points", "module", "courses", "index", current)
			result.Skipped++
			tracker.Skipped(ctx, "no_geometry", nil)
			return
		}

		distM := courseCalculateDistance(course.GeoPoints)

		// Use courseId for dedup only when present. Current exports omit it;
		// courseName would drop distinct courses with the same name, so these
		// rely on their geometry.
		var sourceID string
		var sid *string
		if course.CourseID > 0 {
			sourceID = strconv.FormatInt(course.CourseID, 10)
			sid = &sourceID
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
			reason := importutil.SafeErrorReason(err)
			slog.Warn("garmin courses: dup check failed", "module", "courses", "index", current, "reason", importutil.LogReason(err))
			result.Fail(importutil.FailedEntryNotSaved, course.CourseName, fmt.Sprintf("course %d: %s", current, reason))
			tracker.Error(ctx, errors.New(reason))
			return
		}
		if dup != nil {
			result.Skipped++
			tracker.Skipped(ctx, "duplicate", nil)
			return
		}

		sportType, subType, modifierPatch := garminCourseTypeToSport(course.CourseType)
		sourcePlatform := platform
		elevGain := course.ElevationGain
		elevLoss := course.ElevationLoss
		d := distM

		_, created, err := p.DB.CreateRouteFromImportIfAbsent(ctx, p.UserID, &model.RouteImportData{
			Name:               course.CourseName,
			SportType:          sportType,
			SubType:            subType,
			IsElectric:         modifierPatch.IsElectric != nil && *modifierPatch.IsElectric,
			Profile:            "outdoor",
			GeometryGeoJSON:    geojson,
			WaypointsJSON:      courseWaypointsJSON(course.GeoPoints, course.CoursePoints),
			SegmentsJSON:       "[]",
			TotalDistanceM:     &d,
			TotalElevationGain: &elevGain,
			TotalElevationLoss: &elevLoss,
			SourcePlatform:     &sourcePlatform,
			SourceID:           sid,
		})
		if err != nil {
			reason := importutil.SafeErrorReason(err)
			slog.Warn("garmin courses: create route failed", "module", "courses", "index", current, "reason", importutil.LogReason(err))
			result.Fail(importutil.FailedEntryNotSaved, course.CourseName, fmt.Sprintf("course %d: %s", current, reason))
			tracker.Error(ctx, errors.New(reason))
			return
		}
		if !created {
			result.Skipped++
			tracker.Skipped(ctx, "duplicate", nil)
			return
		}
		tracker.Completed(ctx, "")
		result.Imported++
		if sportType == "unknown" {
			importutil.AddReview(&result.Review, importutil.ReviewRouteSport, course.CourseName)
		}
	}
	for fileIdx, f := range files {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		err := checked[fileIdx].err
		if err == nil {
			_, err = readCourseFile(ctx, p.Source, f, checked[fileIdx].digest, importCourse)
		}
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		if err != nil {
			reason := importutil.SafeErrorReason(err)
			slog.Warn("garmin courses: cannot read file", "module", "courses", "file_index", fileIdx+1, "format", "json", "reason", importutil.LogReason(err))
			result.Fail(importutil.FailedFileUnreadable, f, fmt.Sprintf("courses file %d (json): %s", fileIdx+1, reason))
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

// courseWaypointsJSON converts a Garmin course's markers into route waypoints.
func courseWaypointsJSON(track []GarminGeoPoint, points []GarminCoursePoint) string {
	markers := make([]model.RouteWaypoint, 0, len(points))
	for _, pt := range points {
		if lat, lon, ok := pt.coords(); ok {
			markers = append(markers, routeMarker(lat, lon, pt.label(), pt.pointType()))
		}
	}
	if len(track) < 2 {
		return "[]"
	}
	first, last := track[0], track[len(track)-1]
	return routeWaypointsJSON([2]float64{first.Latitude, first.Longitude}, [2]float64{last.Latitude, last.Longitude}, markers)
}

func routeMarker(lat, lng float64, name, kind string) model.RouteWaypoint {
	marker := model.RouteWaypoint{ID: uuid.NewString(), LatLng: [2]float64{lat, lng}, Type: "via"}
	if name != "" {
		marker.POIName = &name
	}
	if kind != "" {
		marker.POIType = &kind
	}
	return marker
}

// routeWaypointsJSON puts the markers of an imported course between its start
// and end, in the format of planned_routes.waypoints. The route planner takes
// the first and last waypoint as the ends of the route, so markers alone would
// move them. Without markers the planner derives the ends from the track.
func routeWaypointsJSON(start, end [2]float64, markers []model.RouteWaypoint) string {
	if len(markers) == 0 {
		return "[]"
	}
	waypoints := make([]model.RouteWaypoint, 0, len(markers)+2)
	waypoints = append(waypoints, model.RouteWaypoint{ID: uuid.NewString(), LatLng: start, Type: "start"})
	waypoints = append(waypoints, markers...)
	waypoints = append(waypoints, model.RouteWaypoint{ID: uuid.NewString(), LatLng: end, Type: "end"})
	b, err := json.Marshal(waypoints)
	if err != nil {
		return "[]"
	}
	return string(b)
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
