package importer

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

func TestPhotoQueueMetadataRoundTrip(t *testing.T) {
	takenAt := time.Date(2024, 2, 3, 10, 11, 12, 123456789, time.FixedZone("test", 3600))
	lat, lng := 0.0, -0.5
	meta := PhotoMetadata{
		OriginalFilename: "sample.png", ContentType: "image/png",
		TakenAt: &takenAt, Lat: &lat, Lng: &lng, LocationSource: "exif",
	}
	queued := photoMetadataQueueMap(meta)
	if got := queued["taken_at"]; got != "2024-02-03T09:11:12.123456789Z" {
		t.Fatalf("queued timestamp = %v", got)
	}
	if queued["lat"] != lat || queued["lng"] != lng || queued["location_source"] != "exif" || queued["filename"] != "sample.png" {
		t.Fatalf("queued metadata = %#v", queued)
	}
	decoded := photoMetadataFromQueueItem(&database.ImportQueueItem{
		OriginalFilename: meta.OriginalFilename, ContentType: meta.ContentType, Metadata: queued,
	})
	if decoded.TakenAt == nil || !decoded.TakenAt.Equal(takenAt) {
		t.Fatalf("decoded timestamp = %v", decoded.TakenAt)
	}
	decoded.TakenAt = meta.TakenAt
	if !reflect.DeepEqual(decoded, meta) {
		t.Fatalf("decoded metadata = %#v, want %#v", decoded, meta)
	}
}

func TestPhotoQueueMetadataMissingAndInvalidValues(t *testing.T) {
	if got := photoMetadataQueueMap(PhotoMetadata{OriginalFilename: "sample.jpg"}); !reflect.DeepEqual(got, map[string]any{"filename": "sample.jpg"}) {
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
