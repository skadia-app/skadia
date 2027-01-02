package garmin

import (
	"context"
	"encoding/json"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// Reasons for a FIT file that was archived but added nothing.
const (
	skippedDuplicate  = "duplicate"
	skippedDisabled   = "disabled"
	skippedNoData     = "no_data"
	skippedNoGeometry = "no_geometry"
)

// FITResult is the outcome of a FIT file.
type FITResult struct {
	// Type is the type in the file ID.
	Type uint8
	// Handled is false for activities and unknown types, which go through the
	// activity import.
	Handled bool
	// ImportType is the category in the import history, empty for an unknown
	// file type. It is also set if the import failed.
	ImportType string
	// Skipped tells why nothing was stored apart from the archived original. It
	// is empty after an import and after an error.
	Skipped string
}

// Record completes the import history entry of the file, also when the import
// was canceled.
func (r FITResult) Record(ctx context.Context, tracker *database.ImportTracker, err error) {
	ctx = context.WithoutCancel(ctx)
	r.RecordWith(tracker, err, func(write func(context.Context)) { write(ctx) })
}

// RecordWith lets the caller bound each history write independently.
func (r FITResult) RecordWith(tracker *database.ImportTracker, err error, write func(func(context.Context))) {
	write(func(ctx context.Context) { tracker.SetImportType(ctx, r.ImportType) })
	meta, _ := json.Marshal(map[string]any{"fit_file_type": r.Type, "data_type": "non_activity"})
	write(func(ctx context.Context) { tracker.SetMetadata(ctx, meta) })
	write(func(ctx context.Context) { tracker.Finish(ctx, r.Skipped, err) })
}

type fitProcessor func(ctx context.Context, db *database.DB, fs shadowfs.ShadowFS, data []byte, userID string) (skipped string, err error)

type fitType struct {
	importType string
	process    fitProcessor // nil for activities
}

// fitTypes lists every FIT file type Skadia reads. Detection in archives, the
// import and the category in the import history all follow this table.
var fitTypes = map[uint8]fitType{
	fitFileTypeActivity: {importType: model.ImportTypeActivity},
	fitFileTypeWorkout:  {model.ImportTypeWorkout, processWorkoutFIT},
	fitFileTypeCourse:   {model.ImportTypeRoute, processCourseFIT},
	fitFileTypeSegment:  {model.ImportTypeSegment, processSegmentFIT},

	fitFileTypeMonitoringA:     {model.ImportTypeMonitoring, processMonitoringBFIT},
	fitFileTypeMonitoringDaily: {model.ImportTypeMonitoring, processMonitoringBFIT},
	fitFileTypeMonitoringB:     {model.ImportTypeMonitoring, processMonitoringBFIT},
	fitFileTypeSleep:           {model.ImportTypeMonitoring, processSleepFIT},
	fitFileTypeSpO2:            {model.ImportTypeMonitoring, processSpO2FIT},
	fitFileTypeMonitorMain:     {model.ImportTypeMonitoring, processMonitorMainFIT},
	fitFileTypeMetrics:         {model.ImportTypeMonitoring, processMetricsFIT},
	fitFileTypeWeight:          {model.ImportTypeMonitoring, processWeightFIT},
	// A sport profile holds training zones, not measurements. The export groups
	// it with the sensor files, and so does the import history.
	fitFileTypeSport: {model.ImportTypeMonitoring, processSportFIT},
}

// HoldsNoActivity reports whether a FIT file is of a type that Skadia reads, but
// not as an activity.
func HoldsNoActivity(data []byte) bool { return fitTypes[readFITFileType(data)].process != nil }

// RouteFITByType imports a FIT file that is not an activity.
func RouteFITByType(ctx context.Context, db *database.DB, fs shadowfs.ShadowFS, data []byte, userID string, ftype uint8) (FITResult, error) {
	kind := fitTypes[ftype]
	result := FITResult{Type: ftype, ImportType: kind.importType, Handled: kind.process != nil}
	if !result.Handled {
		return result, nil
	}
	var err error
	result.Skipped, err = kind.process(ctx, db, fs, data, userID)
	return result, err
}
