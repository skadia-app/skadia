package importer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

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
			var target *photoHolder
			if tc.activityID != "" {
				target = &photoHolder{id: tc.activityID}
			}
			req := activityPhotoImport{userID: "user-a", target: target, file: photoFile{data: data.Bytes()}, opts: PhotoProcessOptions{EnforceActivityPhotoLimit: tc.enforce}, media: activityPhotoMedia{contentType: "image/jpeg", ext: ".jpg"}}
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
