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
	"strconv"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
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
	files, err := p.Source.FindFiles("DI-Connect-Routing/*_courses_*.json")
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
			reason := importutil.SafeErrorReason(err)
			slog.Warn("garmin courses: dup check failed", "module", "courses", "index", current, "reason", importutil.LogReason(err))
			result.Errors = append(result.Errors, fmt.Sprintf("course %d: %s", current, reason))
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
			reason := importutil.SafeErrorReason(err)
			slog.Warn("garmin courses: create route failed", "module", "courses", "index", current, "reason", importutil.LogReason(err))
			result.Errors = append(result.Errors, fmt.Sprintf("course %d: %s", current, reason))
			tracker.Error(ctx, errors.New(reason))
			return
		}
		tracker.Completed(ctx, "")
		result.Imported++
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
			result.Errors = append(result.Errors, fmt.Sprintf("courses file %d (json): %s", fileIdx+1, reason))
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
