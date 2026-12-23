package garmin

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"testing"

	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// Storage succeeds normally except for the operation selected by the test.
type monitoringOperationStorage struct {
	shadowfs.ShadowFS
	calls int
	put   func(int) error
}

func (s *monitoringOperationStorage) Put(_ context.Context, _ shadowfs.FileEntry, _ io.Reader) (shadowfs.FileRecord, error) {
	s.calls++
	return shadowfs.FileRecord{}, s.put(s.calls)
}

type monitoringObservedSource struct {
	*DirSource
	finds, opens int
	file         *os.File
	beforeOpen   func()
}

func (s *monitoringObservedSource) FindFiles(pattern string) ([]string, error) {
	s.finds++
	return s.DirSource.FindFiles(pattern)
}
func (s *monitoringObservedSource) OpenContained(name string) (*os.File, error) {
	s.opens++
	if s.beforeOpen != nil {
		s.beforeOpen()
	}
	f, err := s.DirSource.OpenContained(name)
	s.file = f
	return f, err
}

func TestMonitoringFinalInterruptedSensorKeepsError(t *testing.T) {
	for _, trailing := range []bool{false, true} {
		t.Run(fmt.Sprint(trailing), func(t *testing.T) {
			db := monitoringTestDB(t)
			user := insertGarminProgressTestUser(t, db)
			fit := monitoringFixture(t)
			entries := [][2]string{{"first.fit", fit}, {"last.fit", fit}}
			if trailing {
				entries = append(entries, [2]string{"note.txt", "normal archive note"})
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			storage := &monitoringOperationStorage{put: func(n int) error {
				if n == 2 {
					cancel()
					return ctx.Err()
				}
				return nil
			}}
			result, err := (&MonitoringFITImporter{}).Import(ctx, ImportParams{Source: monitoringExport(t, entries), DB: db, UserID: user, ShadowFS: storage})
			if !errors.Is(err, context.Canceled) || result.Imported != 1 {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			rows := readMonitoringHistory(t, db, user)
			if len(rows) != 1 || rows[0].status != "error" || rows[0].reason != "canceled" {
				t.Fatalf("history=%+v", rows)
			}
		})
	}
}

func TestMonitoringLateCancellationDoesNotUndoFinishedHistory(t *testing.T) {
	db := monitoringTestDB(t)
	user := insertGarminProgressTestUser(t, db)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	history := monitoringArchiveHistory{}
	history.begin(ctx, &monitoringImport{params: ImportParams{DB: db, UserID: user}})
	history.imported = 1
	history.complete = true
	cancel()
	history.finish(ctx)
	rows := readMonitoringHistory(t, db, user)
	if len(rows) != 1 || rows[0].status != "completed" || rows[0].reason != "" {
		t.Fatalf("history=%+v", rows)
	}
}

func TestMonitoringProgressCancellationStartsNoNewHistory(t *testing.T) {
	db := monitoringTestDB(t)
	user := insertGarminProgressTestUser(t, db)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result, err := (&MonitoringFITImporter{}).Import(ctx, ImportParams{Source: monitoringExport(t, [][2]string{{"sensor.fit", monitoringFixture(t)}}), DB: db, UserID: user, OnProgress: func(int, int, string) { cancel() }, ShadowFS: &archiveOnly{}})
	if !errors.Is(err, context.Canceled) || result.Imported != 0 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if rows := readMonitoringHistory(t, db, user); len(rows) != 0 {
		t.Fatalf("history=%+v", rows)
	}
}

func TestMonitoringRecognizedReadFailuresKeepTheirType(t *testing.T) {
	for _, course := range []bool{false, true} {
		t.Run(fmt.Sprint(course), func(t *testing.T) {
			db := monitoringTestDB(t)
			user := insertGarminProgressTestUser(t, db)
			data, kind := monitoringFixture(t), model.ImportTypeMonitoring
			if course {
				data, kind = string(syntheticCourseFIT(t)), model.ImportTypeRoute
			}
			src := &monitoringObservedSource{DirSource: monitoringExport(t, [][2]string{{"sensor.fit", monitoringFixture(t)}, {"next.fit", data}})}
			result, err := (&MonitoringFITImporter{}).Import(t.Context(), ImportParams{Source: src, DB: db, UserID: user, OnProgress: func(n, _ int, _ string) {
				if n == 2 {
					if err := src.file.Close(); err != nil {
						t.Fatal(err)
					}
				}
			}, ShadowFS: &archiveOnly{},
			})
			if err != nil || result.Imported != 1 || len(result.Errors) != 1 {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			rows := readMonitoringHistory(t, db, user)
			if course {
				if len(rows) != 2 || rows[0].status != "completed" || rows[0].reason != "" || rows[1].importType != kind || rows[1].status != "error" {
					t.Fatalf("history=%+v", rows)
				}
			} else if len(rows) != 1 || rows[0].importType != kind || rows[0].status != "completed" || rows[0].reason == "" {
				t.Fatalf("history=%+v", rows)
			}
		})
	}
}

func TestMonitoringUnsupportedFITLeavesNoHistory(t *testing.T) {
	db := monitoringTestDB(t)
	user := insertGarminProgressTestUser(t, db)
	// A valid settings FIT is not a sensor, course, workout, segment or activity.
	data, err := encodeSyntheticFIT([]proto.Message{syntheticFileID(typedef.FileSettings, syntheticFixtureTimeMin)})
	if err != nil {
		t.Fatal(err)
	}
	src := monitoringExport(t, [][2]string{{"settings.fit", string(data)}})
	if available, count, err := (&MonitoringFITImporter{}).Detect(src); err != nil || available || count != 0 {
		t.Fatalf("settings detect=%v/%d err=%v", available, count, err)
	}
	result, err := (&MonitoringFITImporter{}).Import(t.Context(), ImportParams{Source: src, DB: db, UserID: user, ShadowFS: &archiveOnly{}})
	if err != nil || result.Imported != 0 || len(result.Errors) != 0 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if rows := readMonitoringHistory(t, db, user); len(rows) != 0 {
		t.Fatalf("history=%+v", rows)
	}
}

func TestMonitoringCountsOnlyForProgressConsumer(t *testing.T) {
	for _, progress := range []bool{false, true} {
		t.Run(fmt.Sprint(progress), func(t *testing.T) {
			db := monitoringTestDB(t)
			user := insertGarminProgressTestUser(t, db)
			src := &monitoringObservedSource{DirSource: monitoringExport(t, [][2]string{{"sensor.fit", monitoringFixture(t)}})}
			params := ImportParams{Source: src, DB: db, UserID: user, ShadowFS: &archiveOnly{}}
			if progress {
				params.OnProgress = func(int, int, string) {}
			}
			result, err := (&MonitoringFITImporter{}).Import(t.Context(), params)
			want := 1
			if progress {
				want = 2
			}
			// Every search covers both directory layouts.
			if err != nil || result.Imported != 1 || src.finds != 2*want || src.opens != want {
				t.Fatalf("result=%+v err=%v finds=%d opens=%d", result, err, src.finds, src.opens)
			}
		})
	}
}

type monitoringCancelReader struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (r monitoringCancelReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	r.cancel()
	return n, err
}

func TestMonitoringCanceledProbeCanBeRetried(t *testing.T) {
	src := monitoringExport(t, [][2]string{{"sensor.fit", monitoringFixture(t)}})
	files, err := src.FindFiles("DI_CONNECT/DI-Connect-Uploaded-Files/UploadedFiles_*.zip")
	if err != nil {
		t.Fatal(err)
	}
	zr, err := OpenExportZIP(src, files[0])
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	zr.RegisterDecompressor(zip.Store, func(r io.Reader) io.ReadCloser { return monitoringCancelReader{io.NopCloser(r), cancel} })
	if _, err := zr.probeContext(ctx, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled probe=%v", err)
	}
	zr.RegisterDecompressor(zip.Store, io.NopCloser)
	probe, err := zr.probeContext(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	kind, err := probe.classify(nil)
	if err != nil || kind != fitFileTypeMonitoringB {
		t.Fatalf("retry=%d %v", kind, err)
	}
}

func TestMonitoringDetectStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	src := &monitoringObservedSource{DirSource: monitoringExport(t, [][2]string{{"sensor.fit", monitoringFixture(t)}}, [][2]string{{"sensor.fit", monitoringFixture(t)}}), beforeOpen: cancel}
	_, _, err := (&MonitoringFITImporter{}).detect(ctx, src)
	if !errors.Is(err, context.Canceled) || src.opens != 1 {
		t.Fatalf("opens=%d err=%v", src.opens, err)
	}
}

func TestMonitoringRepeatedCourseIsSkipped(t *testing.T) {
	db := monitoringTestDB(t)
	user := insertGarminProgressTestUser(t, db)
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DELETE FROM routes WHERE user_id=$1`, user) })
	src := monitoringExport(t, [][2]string{{"course.fit", string(syntheticCourseFIT(t))}})
	params := ImportParams{Source: src, DB: db, UserID: user, ShadowFS: &archiveOnly{}}
	first, err := (&MonitoringFITImporter{}).Import(t.Context(), params)
	if err != nil || first.Imported != 1 {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	second, err := (&MonitoringFITImporter{}).Import(t.Context(), params)
	if err != nil || second.Imported != 0 || second.Skipped != 1 || len(second.Errors) != 0 {
		t.Fatalf("repeat=%+v err=%v", second, err)
	}
	rows := readMonitoringHistory(t, db, user)
	if len(rows) != 2 || rows[1].status != "skipped" {
		t.Fatalf("history=%+v", rows)
	}
}

func TestMonitoringOperationTimeoutContinuesWithHealthySensor(t *testing.T) {
	for _, operationErr := range []error{context.DeadlineExceeded, context.Canceled} {
		t.Run(operationErr.Error(), func(t *testing.T) {
			db := monitoringTestDB(t)
			user := insertGarminProgressTestUser(t, db)
			fit := monitoringFixture(t)
			storage := &monitoringOperationStorage{put: func(n int) error {
				if n == 1 {
					return operationErr
				}
				return nil
			}}
			result, err := (&MonitoringFITImporter{}).Import(t.Context(), ImportParams{Source: monitoringExport(t, [][2]string{{"timeout.fit", fit}, {"healthy.fit", fit}}), DB: db, UserID: user, ShadowFS: storage})
			if err != nil || result.Imported != 1 || storage.calls != 2 || len(result.Errors) != 1 {
				t.Fatalf("result=%+v err=%v calls=%d", result, err, storage.calls)
			}
			rows := readMonitoringHistory(t, db, user)
			if len(rows) != 1 || rows[0].status != "completed" || rows[0].reason == "" {
				t.Fatalf("history=%+v", rows)
			}
		})
	}
}

func TestMonitoringParentCancellationSurvivesWrappedStorageError(t *testing.T) {
	db := monitoringTestDB(t)
	user := insertGarminProgressTestUser(t, db)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fit := monitoringFixture(t)
	storage := &monitoringOperationStorage{put: func(n int) error {
		if n == 2 {
			cancel()
			return fmt.Errorf("storage write: %w", io.ErrClosedPipe)
		}
		return nil
	}}
	_, err := (&MonitoringFITImporter{}).Import(ctx, ImportParams{Source: monitoringExport(t, [][2]string{{"first.fit", fit}, {"last.fit", fit}}), DB: db, UserID: user, ShadowFS: storage})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	rows := readMonitoringHistory(t, db, user)
	if len(rows) != 1 || rows[0].status != "error" || rows[0].reason != "canceled" {
		t.Fatalf("history=%+v", rows)
	}
}

func TestMonitoringAlreadyCanceledDoesNotFindArchives(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	src := &monitoringObservedSource{DirSource: monitoringExport(t)}
	_, err := (&MonitoringFITImporter{}).Import(ctx, ImportParams{Source: src, ShadowFS: &archiveOnly{}})
	if !errors.Is(err, context.Canceled) || src.finds != 0 || src.opens != 0 {
		t.Fatalf("err=%v finds=%d opens=%d", err, src.finds, src.opens)
	}
}

func TestMonitoringSupportedCountMatchesFinalProgress(t *testing.T) {
	db := monitoringTestDB(t)
	user := insertGarminProgressTestUser(t, db)
	settings, err := encodeSyntheticFIT([]proto.Message{syntheticFileID(typedef.FileSettings, syntheticFixtureTimeMin)})
	if err != nil {
		t.Fatal(err)
	}
	src := monitoringExport(t, [][2]string{{"sensor.fit", monitoringFixture(t)}, {"settings.fit", string(settings)}})
	if available, count, err := (&MonitoringFITImporter{}).Detect(src); err != nil || !available || count != 1 {
		t.Fatalf("detect=%v/%d err=%v", available, count, err)
	}
	var progress []string
	result, err := (&MonitoringFITImporter{}).Import(t.Context(), ImportParams{Source: src, DB: db, UserID: user, OnProgress: func(_, _ int, msg string) { progress = append(progress, msg) }, ShadowFS: &archiveOnly{}})
	if err != nil || result.Imported != 1 || len(result.Errors) != 0 || len(progress) != 1 || progress[0] != "monitoring: 1/1" {
		t.Fatalf("result=%+v err=%v progress=%v", result, err, progress)
	}
	rows := readMonitoringHistory(t, db, user)
	if len(rows) != 1 || rows[0].importType != model.ImportTypeMonitoring || rows[0].status != "completed" {
		t.Fatalf("history=%+v", rows)
	}
}

func TestMonitoringSingleRecognizedReadFailureHasSensorHistory(t *testing.T) {
	db := monitoringTestDB(t)
	user := insertGarminProgressTestUser(t, db)
	src := &monitoringObservedSource{DirSource: monitoringExport(t, [][2]string{{"sensor.fit", monitoringFixture(t)}})}
	result, err := (&MonitoringFITImporter{}).Import(t.Context(), ImportParams{Source: src, DB: db, UserID: user, OnProgress: func(int, int, string) {
		if err := src.file.Close(); err != nil {
			t.Fatal(err)
		}
	}, ShadowFS: &archiveOnly{},
	})
	if err != nil || result.Imported != 0 || len(result.Errors) != 1 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	rows := readMonitoringHistory(t, db, user)
	if len(rows) != 1 || rows[0].importType != model.ImportTypeMonitoring || rows[0].status != "error" || rows[0].reason == "" {
		t.Fatalf("history=%+v", rows)
	}
}
