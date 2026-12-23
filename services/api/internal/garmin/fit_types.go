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
	tracker.SetImportType(ctx, r.ImportType)
	meta, _ := json.Marshal(map[string]any{"fit_file_type": r.Type, "data_type": "non_activity"})
	tracker.SetMetadata(ctx, meta)
	tracker.Finish(ctx, r.Skipped, err)
}

type fitProcessor func(ctx context.Context, db *database.DB, fs shadowfs.ShadowFS, data []byte, userID string, window *monitoringWindow) (skipped string, err error)

type fitType struct {
	importType string
	process    fitProcessor // nil for activities
}

// fitTypes lists every FIT file type Skadia reads. Detection in archives, the
// import and the category in the import history all follow this table.
var fitTypes = map[uint8]fitType{
	fitFileTypeActivity: {importType: model.ImportTypeActivity},
	fitFileTypeWorkout:  {model.ImportTypeWorkout, withoutSamples(processWorkoutFIT)},
	fitFileTypeCourse:   {model.ImportTypeRoute, withoutSamples(processCourseFIT)},
	fitFileTypeSegment:  {model.ImportTypeSegment, withoutSamples(processSegmentFIT)},

	fitFileTypeMonitoringA:     {model.ImportTypeMonitoring, processMonitoringBFIT},
	fitFileTypeMonitoringDaily: {model.ImportTypeMonitoring, processMonitoringBFIT},
	fitFileTypeMonitoringB:     {model.ImportTypeMonitoring, processMonitoringBFIT},
	fitFileTypeSleep:           {model.ImportTypeMonitoring, processSleepFIT},
	fitFileTypeSpO2:            {model.ImportTypeMonitoring, withoutSamples(processSpO2FIT)},
	fitFileTypeMonitorMain:     {model.ImportTypeMonitoring, withoutSamples(processMonitorMainFIT)},
	fitFileTypeMetrics:         {model.ImportTypeMonitoring, withoutSamples(processMetricsFIT)},
	fitFileTypeWeight:          {model.ImportTypeMonitoring, withoutSamples(processWeightFIT)},
	// A sport profile holds training zones, not measurements. The export groups
	// it with the sensor files, and so does the import history.
	fitFileTypeSport: {model.ImportTypeMonitoring, withoutSamples(processSportFIT)},
}

func withoutSamples(process func(context.Context, *database.DB, shadowfs.ShadowFS, []byte, string) (string, error)) fitProcessor {
	return func(ctx context.Context, db *database.DB, fs shadowfs.ShadowFS, data []byte, userID string, _ *monitoringWindow) (string, error) {
		return process(ctx, db, fs, data, userID)
	}
}

// RouteFITByType imports a FIT file that is not an activity.
func RouteFITByType(ctx context.Context, db *database.DB, fs shadowfs.ShadowFS, data []byte, userID string, ftype uint8) (FITResult, error) {
	return routeFITByType(ctx, db, fs, data, userID, ftype, nil)
}

func routeFITByType(ctx context.Context, db *database.DB, fs shadowfs.ShadowFS, data []byte, userID string, ftype uint8, window *monitoringWindow) (FITResult, error) {
	kind := fitTypes[ftype]
	result := FITResult{Type: ftype, ImportType: kind.importType, Handled: kind.process != nil}
	if !result.Handled {
		return result, nil
	}
	var err error
	result.Skipped, err = kind.process(ctx, db, fs, data, userID, window)
	return result, err
}
