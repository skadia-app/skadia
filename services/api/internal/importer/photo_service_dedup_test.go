package importer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

func TestPhotoDuplicateMetadataEligibility(t *testing.T) {
	takenAt, coordinate, source := time.Unix(100, 0), 0.0, "exif"
	complete := database.PhotoHashRow{TakenAt: &takenAt, Lat: &coordinate, Lng: &coordinate, LocationSource: &source}
	for _, tc := range []struct {
		meta   PhotoMetadata
		source string
	}{
		{PhotoMetadata{TakenAt: &takenAt}, ""}, {PhotoMetadata{Lat: &coordinate}, ""},
		{PhotoMetadata{Lng: &coordinate}, ""}, {PhotoMetadata{}, "exif"},
	} {
		if !canEnrichActivityPhotoMetadata(database.PhotoHashRow{}, tc.meta, tc.source) {
			t.Fatalf("missing metadata not eligible: %#v", tc)
		}
		if canEnrichActivityPhotoMetadata(complete, tc.meta, tc.source) {
			t.Fatalf("complete metadata eligible: %#v", tc)
		}
	}
	if canEnrichActivityPhotoMetadata(database.PhotoHashRow{}, PhotoMetadata{}, "") {
		t.Fatal("empty metadata eligible")
	}
	for _, source := range []string{"exif", "activity_track", "manual"} {
		if sanitizePhotoLocationSource(source) != source {
			t.Fatalf("valid source rejected: %s", source)
		}
	}
	if sanitizePhotoLocationSource("unknown") != "" {
		t.Fatal("unknown location source accepted")
	}
}

func TestPhotoUniqueHashViolationClassification(t *testing.T) {
	unique := &pgconn.PgError{Code: "23505", ConstraintName: "activity_photos_user_hash_unique"}
	for _, err := range []error{unique, fmt.Errorf("wrapped: %w", unique)} {
		if !isActivityPhotoUniqueHashViolation(err) {
			t.Fatalf("unique error not classified: %v", err)
		}
	}
	for _, err := range []error{nil, errors.New("other"), &pgconn.PgError{Code: "23505", ConstraintName: "other"}, &pgconn.PgError{Code: "23503", ConstraintName: "activity_photos_user_hash_unique"}} {
		if isActivityPhotoUniqueHashViolation(err) {
			t.Fatalf("unrelated error classified: %v", err)
		}
	}
}

func TestPhotoDuplicateWithoutHashSkipsLookup(t *testing.T) {
	result, err := (&Service{}).findActivityPhotoNearDuplicate(context.Background(), activityPhotoImport{})
	if result != nil || err != nil {
		t.Fatalf("without hash = %#v, %v", result, err)
	}
	if activityIDForStoredPhoto("stored", "requested") != "stored" || activityIDForStoredPhoto("", "requested") != "requested" {
		t.Fatal("stored activity preference changed")
	}
}

func TestPhotoCreateGuardRunsBeforeStorage(t *testing.T) {
	for _, tc := range []struct {
		name, activityID string
		enforce, reject  bool
		calls, releases  int
	}{
		{"disabled", "activity-a", false, false, 0, 0},
		{"no activity", "", true, false, 0, 0},
		{"rejected", "activity-a", true, true, 1, 0},
		{"released after storage error", "activity-a", true, false, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, releases := 0, 0
			guardErr := errors.New("photo limit")
			svc := &Service{ActivityPhotoCreateGuard: func(_ context.Context, userID, activityID string) (func(), error) {
				calls++
				if userID != "user-a" || activityID != tc.activityID {
					t.Fatalf("guard scope = %s/%s", userID, activityID)
				}
				if tc.reject {
					return nil, guardErr
				}
				return func() { releases++ }, nil
			}}
			var data bytes.Buffer
			if err := jpeg.Encode(&data, image.NewRGBA(image.Rect(0, 0, 16, 16)), nil); err != nil {
				t.Fatal(err)
			}
			req := activityPhotoImport{userID: "user-a", activityID: tc.activityID, photoBytes: data.Bytes(), opts: PhotoProcessOptions{EnforceActivityPhotoLimit: tc.enforce}, media: activityPhotoMedia{contentType: "image/jpeg", ext: ".jpg"}}
			_, err := svc.createActivityPhoto(context.Background(), req)
			if err == nil || tc.reject && !errors.Is(err, guardErr) {
				t.Fatalf("create error = %v", err)
			}
			if calls != tc.calls || releases != tc.releases {
				t.Fatalf("guard calls/releases = %d/%d, want %d/%d", calls, releases, tc.calls, tc.releases)
			}
		})
	}
}
