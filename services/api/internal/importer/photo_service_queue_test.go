package importer

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/photofile"
)

func TestPhotoQueueMetadataRoundTrip(t *testing.T) {
	takenAt := time.Date(2024, 2, 3, 10, 11, 12, 123456789, time.FixedZone("test", 3600))
	lat, lng := 0.0, -0.5
	file := photoFile{
		source: PhotoMetadata{OriginalFilename: "sample.png", ContentType: "image/png"},
		own:    photofile.Metadata{Lat: &lat, Lng: &lng},
	}
	queued := photoQueueMetadata(file, &takenAt)
	if got := queued["taken_at"]; got != "2024-02-03T09:11:12.123456789Z" {
		t.Fatalf("queued timestamp = %v", got)
	}
	if queued["lat"] != lat || queued["lng"] != lng || queued["location_source"] != "exif" || queued["filename"] != "sample.png" {
		t.Fatalf("queued metadata = %#v", queued)
	}
	decoded := photoMetadataFromQueueItem(&database.ImportQueueItem{
		OriginalFilename: "sample.png", ContentType: "image/png", Metadata: queued,
	})
	if decoded.TakenAt == nil || !decoded.TakenAt.Equal(takenAt) {
		t.Fatalf("decoded timestamp = %v", decoded.TakenAt)
	}
	decoded.TakenAt = nil
	want := file.source
	want.Lat, want.Lng = &lat, &lng
	if !reflect.DeepEqual(decoded, want) {
		t.Fatalf("decoded metadata = %#v, want %#v", decoded, want)
	}
	file = photoFile{source: want}
	if queued = photoQueueMetadata(file, nil); queued["lat"] != lat || queued["location_source"] != nil || queued["taken_at"] != nil {
		t.Fatalf("metadata with a place the source names = %#v", queued)
	}
}

func TestPhotoQueueMetadataMissingAndInvalidValues(t *testing.T) {
	if got := photoQueueMetadata(photoFile{source: PhotoMetadata{OriginalFilename: "sample.jpg"}}, nil); !reflect.DeepEqual(got, map[string]any{"filename": "sample.jpg"}) {
		t.Fatalf("empty metadata = %#v", got)
	}
	want := PhotoMetadata{OriginalFilename: "sample.jpg", ContentType: "image/jpeg"}
	for _, values := range []map[string]any{nil, {
		"taken_at": "invalid", "lat": "1", "lng": true, "location_source": 1,
	}} {
		got := photoMetadataFromQueueItem(&database.ImportQueueItem{
			OriginalFilename: want.OriginalFilename, ContentType: want.ContentType, Metadata: values,
		})
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("invalid metadata produced %#v", got)
		}
	}
}

func TestPhotoQueueNumericMetadata(t *testing.T) {
	for _, input := range []any{float64(2), float32(2), int(2), int64(2)} {
		if got, ok := queueFloat64(input); !ok || got != 2 {
			t.Errorf("queueFloat64(%T) = %v, %v", input, got, ok)
		}
	}
	for _, input := range []any{nil, "2", true, uint(2), int32(2)} {
		if got, ok := queueFloat64(input); ok || got != 0 {
			t.Errorf("queueFloat64(%T) = %v, %v, want 0, false", input, got, ok)
		}
	}
}

func TestQueuedPhotoCompensationRequiresCreationOwnership(t *testing.T) {
	for _, status := range []string{"duplicate_exact", "duplicate_phash", "replaced", ""} {
		t.Run(status, func(t *testing.T) {
			defer func() {
				if recover() != nil {
					t.Error("compensation accessed storage before establishing creation ownership")
				}
			}()
			// An incomplete journal must fail closed before accessing the database.
			svc := &Service{DB: &database.DB{}}
			result := &PhotoResult{PhotoID: "photo-a", Status: status}
			if err := svc.compensateFailedQueuedPhotoResolve(context.Background(), "user-a", result, &queuedPhotoMutationSnapshot{}); err == nil {
				t.Fatal("compensation accepted a photo not created by this resolution")
			}
		})
	}
}

func TestQueuedPhotoAcknowledgementUsesCallerLifetime(t *testing.T) {
	resolveFailure := errors.New("synthetic queue resolution failure")
	for _, tc := range []struct {
		name           string
		cancelCaller   bool
		callerDeadline bool
		resolveErr     error
		wantErr        error
	}{
		{name: "processing deadline alone does not reject success"},
		{name: "caller cancellation remains effective", cancelCaller: true, wantErr: context.Canceled},
		{name: "caller deadline remains effective", callerDeadline: true, wantErr: context.DeadlineExceeded},
		{name: "queue failure remains effective", resolveErr: resolveFailure, wantErr: resolveFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				callerCtx, cancelCaller := context.WithCancel(context.Background())
				defer cancelCaller()
				if tc.callerDeadline {
					var cancel context.CancelFunc
					callerCtx, cancel = context.WithTimeout(callerCtx, 3*time.Millisecond)
					defer cancel()
				}
				processingCtx, cancelProcessing := context.WithTimeout(callerCtx, time.Millisecond)
				defer cancelProcessing()
				completed := &PhotoResult{PhotoID: "photo-a", ActivityID: "activity-a", Status: "replaced"}
				resolved := 0
				got, err := processAndResolveQueuedPhoto(callerCtx, processingCtx,
					func(ctx context.Context) (*PhotoResult, error) {
						if ctx != processingCtx {
							t.Fatal("processing did not receive its bounded context")
						}
						// Model successful processing whose detached storage cleanup
						// outlasts the internal media timer, without a real backend.
						<-ctx.Done()
						if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
							t.Fatalf("processing timer error = %v", ctx.Err())
						}
						if tc.cancelCaller {
							cancelCaller()
						}
						if tc.callerDeadline {
							<-callerCtx.Done()
						}
						return completed, nil
					},
					func(ctx context.Context, result *PhotoResult) error {
						resolved++
						if result != completed {
							t.Fatal("acknowledgement lost the completed photo result")
						}
						if err := ctx.Err(); err != nil {
							return err
						}
						return tc.resolveErr
					})
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("resolution error = %v, want %v", err, tc.wantErr)
				}
				if resolved != 1 {
					t.Fatalf("resolution attempts = %d, want 1", resolved)
				}
				if tc.wantErr == nil && got != completed {
					t.Fatalf("resolution result = %#v, want completed photo", got)
				}
				if tc.wantErr != nil && got != nil {
					t.Fatalf("failed resolution returned success: %#v", got)
				}
			})
		})
	}
}

func TestQueuedPhotoAcknowledgementRequiresSuccessfulProcessing(t *testing.T) {
	processFailure := errors.New("synthetic photo processing failure")
	for _, tc := range []struct {
		name   string
		result *PhotoResult
		err    error
	}{
		{name: "processing failed", err: processFailure},
		{name: "photo rejected", result: &PhotoResult{Status: "error"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := processAndResolveQueuedPhoto(context.Background(), context.Background(),
				func(context.Context) (*PhotoResult, error) { return tc.result, tc.err },
				func(context.Context, *PhotoResult) error {
					t.Fatal("unsuccessful processing acknowledged the queue item")
					return nil
				})
			if !errors.Is(err, tc.err) || got != tc.result {
				t.Fatalf("result = %#v, error = %v; want %#v, %v", got, err, tc.result, tc.err)
			}
		})
	}
}
