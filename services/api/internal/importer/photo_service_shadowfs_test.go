package importer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestProcessPhotoReplacementStoresNewOriginalAndArchivesOld(t *testing.T) {
	ctx := context.Background()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
	setPhotoPhashThreshold(t, pool, userID, 64)

	small := encodeJPEGImage(t, photoPatternImage(300, 300), 90)
	created, err := svc.ProcessPhoto(ctx, userID, activityID, small, PhotoMetadata{
		OriginalFilename: "small.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto created: %v", err)
	}
	if created.Status != "created" {
		t.Fatalf("first ProcessPhoto status = %q, want created", created.Status)
	}
	oldFileID := photoFileID(t, pool, created.PhotoID)

	large := encodeJPEGImage(t, photoPatternImage(600, 600), 90)
	replaced, err := svc.ProcessPhoto(ctx, userID, activityID, large, PhotoMetadata{
		OriginalFilename: "large.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto replaced: %v", err)
	}
	if replaced.Status != "replaced" {
		t.Fatalf("second ProcessPhoto status = %q, want replaced", replaced.Status)
	}
	if replaced.PhotoID != created.PhotoID {
		t.Fatalf("replaced photo id = %q, want existing %q", replaced.PhotoID, created.PhotoID)
	}

	newFileID := photoFileID(t, pool, created.PhotoID)
	if newFileID == "" {
		t.Fatal("replacement left activity_photos.file_id empty")
	}
	if newFileID == oldFileID {
		t.Fatalf("replacement kept old file_id %q; want a new original file", oldFileID)
	}

	assertUserFileStatus(t, pool, userID, oldFileID, "archived", newFileID)
	assertUserFileStatus(t, pool, userID, newFileID, "active", "")
	if got := activeMediaCount(t, pool, userID); got != 1 {
		t.Fatalf("active media user_files after replacement = %d, want 1", got)
	}
	if got := fileHashForUserFile(t, pool, userID, newFileID); got != sha256Hex(large) {
		t.Fatalf("replacement active file hash = %q, want %q", got, sha256Hex(large))
	}
}

func TestProcessPhotoReplacementNetsOldOriginalForQuota(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	userID := insertImporterPhotoTestUser(t, pool)
	activityID := insertImporterPhotoTestActivity(t, db, userID)
	setPhotoPhashThreshold(t, pool, userID, 64)

	small := encodeJPEGImage(t, photoPatternImage(120, 120), 90)
	large := encodeJPEGImage(t, photoPatternImage(240, 240), 90)
	dir := t.TempDir()
	fs := shadowfs.NewUnifiedShadowFS(pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 1, int64(len(large)+1), "", "", "")
	svc := NewService(db, fs, nil)

	created, err := svc.ProcessPhoto(ctx, userID, activityID, small, PhotoMetadata{
		OriginalFilename: "quota-small.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto created: %v", err)
	}
	oldFileID := photoFileID(t, pool, created.PhotoID)

	replaced, err := svc.ProcessPhoto(ctx, userID, activityID, large, PhotoMetadata{
		OriginalFilename: "quota-large.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto replacement should net old original before quota check: %v", err)
	}
	if replaced.Status != "replaced" {
		t.Fatalf("replacement status = %q, want replaced", replaced.Status)
	}
	newFileID := photoFileID(t, pool, created.PhotoID)
	if newFileID == "" || newFileID == oldFileID {
		t.Fatalf("replacement file_id = %q, old %q; want new file", newFileID, oldFileID)
	}
	assertUserFileStatus(t, pool, userID, oldFileID, "archived", newFileID)
	assertUserFileStatus(t, pool, userID, newFileID, "active", "")
	if got := activeMediaCount(t, pool, userID); got != 1 {
		t.Fatalf("active media after quota-netted replacement = %d, want 1", got)
	}
}

func TestProcessPhotoReplacementRefreshesDerivativesAndContentMetadata(t *testing.T) {
	ctx := context.Background()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
	publisher := &recordingPhotoEmbedPublisher{}
	svc.PhotoEmbedPublisher = publisher
	setPhotoPhashThreshold(t, pool, userID, 64)

	small := encodeJPEGImage(t, photoPatternImage(2600, 2600), 90)
	created, err := svc.ProcessPhoto(ctx, userID, activityID, small, PhotoMetadata{
		OriginalFilename: "small.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto created: %v", err)
	}
	if created.Status != "created" {
		t.Fatalf("first ProcessPhoto status = %q, want created", created.Status)
	}
	oldThumbID := activePhotoDerivedFileID(t, pool, userID, created.PhotoID, "thumb")
	oldPreviewID := activePhotoDerivedFileID(t, pool, userID, created.PhotoID, "preview")
	setPhotoClipEmbedding(t, pool, created.PhotoID)
	oldOriginalID := photoFileID(t, pool, created.PhotoID)
	oldTypes := map[string]string{oldOriginalID: "media", oldThumbID: "thumb", oldPreviewID: "preview"}
	stored := make(map[string]string)
	var storageOrder []string
	svc.ShadowFS = &photoReplacementStorageObserver{
		ShadowFS: svc.ShadowFS,
		afterPut: func(entry shadowfs.FileEntry, rec shadowfs.FileRecord) {
			stored[entry.FileType] = rec.ID
			storageOrder = append(storageOrder, "put:"+entry.FileType)
		},
		beforeArchive: func(oldID, newID string) {
			fileType, ok := oldTypes[oldID]
			if !ok || newID == "" || stored[fileType] != newID {
				t.Fatalf("archiving %q before its replacement %q was stored", oldID, newID)
			}
			if fileType == "media" && photoFileID(t, pool, created.PhotoID) != newID {
				t.Fatal("original archived before the replacement was committed")
			}
			storageOrder = append(storageOrder, "archive:"+fileType)
		},
	}

	large := encodePNGImage(t, photoPatternImage(2800, 2800))
	replaced, err := svc.ProcessPhoto(ctx, userID, activityID, large, PhotoMetadata{
		OriginalFilename: "large.png",
		ContentType:      "image/png",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto replaced: %v", err)
	}
	if replaced.Status != "replaced" {
		t.Fatalf("replacement status = %q, want replaced", replaced.Status)
	}
	if got, want := strings.Join(storageOrder, ","), "put:media,archive:media,put:thumb,put:preview,archive:thumb,archive:preview"; got != want {
		t.Fatalf("replacement storage order = %q, want %q", got, want)
	}

	var filename, contentType string
	var clipIsNull bool
	if err := pool.QueryRow(ctx, `
		SELECT original_filename, content_type, clip_embedding IS NULL
		FROM activity_photos
		WHERE id = $1`,
		created.PhotoID,
	).Scan(&filename, &contentType, &clipIsNull); err != nil {
		t.Fatalf("select replacement metadata: %v", err)
	}
	if filename != "large.png" {
		t.Fatalf("original_filename = %q, want large.png", filename)
	}
	if contentType != "image/png" {
		t.Fatalf("content_type = %q, want image/png", contentType)
	}
	if !clipIsNull {
		t.Fatal("clip_embedding was not cleared after replacing original bytes")
	}

	newThumbID := activePhotoDerivedFileID(t, pool, userID, created.PhotoID, "thumb")
	newPreviewID := activePhotoDerivedFileID(t, pool, userID, created.PhotoID, "preview")
	if newThumbID == "" || newPreviewID == "" {
		t.Fatalf("replacement missing derivatives: thumb=%q preview=%q", newThumbID, newPreviewID)
	}
	if newThumbID == oldThumbID {
		t.Fatalf("replacement kept old thumb %q", oldThumbID)
	}
	if newPreviewID == oldPreviewID {
		t.Fatalf("replacement kept old preview %q", oldPreviewID)
	}
	assertUserFileStatus(t, pool, userID, oldThumbID, "archived", newThumbID)
	assertUserFileStatus(t, pool, userID, oldPreviewID, "archived", newPreviewID)

	if len(publisher.events) != 2 {
		t.Fatalf("photo embed events = %d, want 2", len(publisher.events))
	}
	last := publisher.events[len(publisher.events)-1]
	if last.PhotoID != created.PhotoID || last.FileID != photoFileID(t, pool, created.PhotoID) || last.ContentType != "image/png" {
		t.Fatalf("replacement embed event = %#v", last)
	}
}

func TestReplaceActivityPhotoVideoOriginalUsesProbedMetadata(t *testing.T) {
	ctx := context.Background()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
	setPhotoPhashThreshold(t, pool, userID, 64)

	small := encodeJPEGImage(t, photoPatternImage(2600, 2600), 90)
	created, err := svc.ProcessPhoto(ctx, userID, activityID, small, PhotoMetadata{
		OriginalFilename: "small.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto created: %v", err)
	}
	if created.Status != "created" {
		t.Fatalf("first status = %q, want created", created.Status)
	}
	oldThumbID := activePhotoDerivedFileID(t, pool, userID, created.PhotoID, "thumb")
	oldPreviewID := activePhotoDerivedFileID(t, pool, userID, created.PhotoID, "preview")
	if _, err := pool.Exec(ctx,
		`UPDATE activity_photos SET width = 64, height = 64 WHERE id = $1 AND user_id = $2`,
		created.PhotoID, userID,
	); err != nil {
		t.Fatalf("shrink stored dimensions for replacement fixture: %v", err)
	}

	bogusDuration := 999.0
	bogusWidth, bogusHeight := 999, 999
	large := generateTestVideoOrSkip(t, 128, 128, 2)
	replaced, err := svc.replaceActivityPhotoOriginal(ctx, replaceActivityPhotoOriginalRequest{
		userID:      userID,
		activityID:  activityID,
		photoID:     created.PhotoID,
		photoBytes:  large,
		contentType: "video/mp4",
		fileHash:    sha256Hex(large),
		pHash:       created.PHash,
		width:       128,
		height:      128,
		meta: PhotoMetadata{
			OriginalFilename: "large.mp4",
			ContentType:      "video/mp4",
			DurationS:        &bogusDuration,
			VideoWidth:       &bogusWidth,
			VideoHeight:      &bogusHeight,
		},
	})
	if err != nil {
		t.Fatalf("replaceActivityPhotoOriginal video: %v", err)
	}
	if replaced.Status != "replaced" {
		t.Fatalf("video replacement status = %q, want replaced", replaced.Status)
	}

	var duration float64
	var videoWidth, videoHeight int
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(duration_s, 0), COALESCE(video_width, 0), COALESCE(video_height, 0)
		FROM activity_photos
		WHERE id = $1 AND user_id = $2`,
		created.PhotoID, userID,
	).Scan(&duration, &videoWidth, &videoHeight); err != nil {
		t.Fatalf("select video replacement metadata: %v", err)
	}
	if duration <= 0 || duration >= 10 {
		t.Fatalf("duration_s = %f, want probed short video duration", duration)
	}
	if videoWidth != 128 || videoHeight != 128 {
		t.Fatalf("video dimensions = %dx%d, want probed 128x128", videoWidth, videoHeight)
	}

	newThumbID := activePhotoDerivedFileID(t, pool, userID, created.PhotoID, "thumb")
	newPreviewID := activePhotoDerivedFileID(t, pool, userID, created.PhotoID, "preview")
	if newThumbID == "" || newPreviewID == "" {
		t.Fatalf("video replacement missing derivatives: thumb=%q preview=%q", newThumbID, newPreviewID)
	}
	if newThumbID == oldThumbID || newPreviewID == oldPreviewID {
		t.Fatalf("video replacement did not refresh derivatives: old thumb=%q new thumb=%q old preview=%q new preview=%q", oldThumbID, newThumbID, oldPreviewID, newPreviewID)
	}
}

func TestProcessPhotoExactDuplicateDoesNotWriteAnotherOriginal(t *testing.T) {
	ctx := context.Background()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)

	body := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 20, G: 90, B: 230, A: 255}, 90)
	created, err := svc.ProcessPhoto(ctx, userID, activityID, body, PhotoMetadata{
		OriginalFilename: "exact-a.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto created: %v", err)
	}
	if created.Status != "created" {
		t.Fatalf("first ProcessPhoto status = %q, want created", created.Status)
	}
	beforeFileID := photoFileID(t, pool, created.PhotoID)

	duplicate, err := svc.ProcessPhoto(ctx, userID, activityID, body, PhotoMetadata{
		OriginalFilename: "exact-b.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto duplicate: %v", err)
	}
	if duplicate.Status != "duplicate_exact" {
		t.Fatalf("duplicate status = %q, want duplicate_exact", duplicate.Status)
	}
	if got := activeMediaCount(t, pool, userID); got != 1 {
		t.Fatalf("active media user_files after exact duplicate = %d, want 1", got)
	}
	if got := photoFileID(t, pool, created.PhotoID); got != beforeFileID {
		t.Fatalf("exact duplicate changed file_id from %q to %q", beforeFileID, got)
	}
}

func TestProcessPhotoExactDuplicateIsIsolatedAcrossUsers(t *testing.T) {
	ctx := context.Background()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
	otherUserID := insertImporterPhotoTestUser(t, pool)
	otherActivityID := insertImporterPhotoTestActivity(t, svc.DB, otherUserID)

	body := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 15, G: 110, B: 210, A: 255}, 90)
	created, err := svc.ProcessPhoto(ctx, userID, activityID, body, PhotoMetadata{
		OriginalFilename: "user-a.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto user A: %v", err)
	}
	other, err := svc.ProcessPhoto(ctx, otherUserID, otherActivityID, body, PhotoMetadata{
		OriginalFilename: "user-b.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto user B: %v", err)
	}
	if created.Status != "created" || other.Status != "created" {
		t.Fatalf("statuses = %q/%q, want created/created", created.Status, other.Status)
	}
	if created.PhotoID == other.PhotoID {
		t.Fatalf("cross-user exact duplicate reused photo id %q", created.PhotoID)
	}
	if got := activeMediaCount(t, pool, userID); got != 1 {
		t.Fatalf("user A active media = %d, want 1", got)
	}
	if got := activeMediaCount(t, pool, otherUserID); got != 1 {
		t.Fatalf("user B active media = %d, want 1", got)
	}
}

func TestProcessPhotoDefaultDoesNotEnforceInteractiveLimit(t *testing.T) {
	ctx := context.Background()
	svc, _, userID, activityID := newPhotoServiceStorageFixture(t)
	svc.ActivityPhotoCreateGuard = func(context.Context, string, string) (func(), error) {
		return nil, &ActivityPhotoLimitError{ActivityID: activityID, Limit: 0, Current: 0}
	}

	body := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 20, G: 80, B: 210, A: 255}, 90)
	created, err := svc.ProcessPhoto(ctx, userID, activityID, body, PhotoMetadata{
		OriginalFilename: "external-default.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto default should not enforce interactive limit: %v", err)
	}
	if created.Status != "created" {
		t.Fatalf("ProcessPhoto default status = %q, want created", created.Status)
	}

	limitedSvc, _, limitedUserID, limitedActivityID := newPhotoServiceStorageFixture(t)
	limitedSvc.ActivityPhotoCreateGuard = func(context.Context, string, string) (func(), error) {
		return nil, &ActivityPhotoLimitError{ActivityID: limitedActivityID, Limit: 0, Current: 0}
	}
	_, err = limitedSvc.ProcessPhotoWithOptions(ctx, limitedUserID, limitedActivityID, jpegPhotoTestBytes(t, 25, 25, color.RGBA{R: 210, G: 80, B: 20, A: 255}, 90), PhotoMetadata{
		OriginalFilename: "interactive.jpg",
		ContentType:      "image/jpeg",
	}, PhotoProcessOptions{EnforceActivityPhotoLimit: true})
	if !errors.Is(err, ErrActivityPhotoLimitExceeded) {
		t.Fatalf("ProcessPhotoWithOptions err=%v, want ErrActivityPhotoLimitExceeded", err)
	}
}

func TestProcessPhotoExactDuplicateIsUserWide(t *testing.T) {
	ctx := context.Background()
	svc, pool, userID, activityA := newPhotoServiceStorageFixture(t)
	activityB := insertImporterPhotoTestActivity(t, svc.DB, userID)

	body := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 80, G: 140, B: 220, A: 255}, 90)
	created, err := svc.ProcessPhoto(ctx, userID, activityA, body, PhotoMetadata{
		OriginalFilename: "activity-a.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto created: %v", err)
	}
	if created.Status != "created" {
		t.Fatalf("first ProcessPhoto status = %q, want created", created.Status)
	}

	duplicate, err := svc.ProcessPhoto(ctx, userID, activityB, body, PhotoMetadata{
		OriginalFilename: "activity-b.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto duplicate: %v", err)
	}
	if duplicate.Status != "duplicate_exact" {
		t.Fatalf("duplicate status = %q, want duplicate_exact", duplicate.Status)
	}
	if got := activeMediaCount(t, pool, userID); got != 1 {
		t.Fatalf("active media user_files after user-wide exact duplicate = %d, want 1", got)
	}
	if got := activityPhotoRowCount(t, pool, userID); got != 1 {
		t.Fatalf("activity_photos rows after user-wide exact duplicate = %d, want 1", got)
	}
}

func TestProcessPhotoExactDuplicateReattachesLegacyNullActivityPhoto(t *testing.T) {
	ctx := context.Background()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)

	body := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 40, G: 160, B: 90, A: 255}, 90)
	created, err := svc.ProcessPhoto(ctx, userID, activityID, body, PhotoMetadata{
		OriginalFilename: "legacy-exact.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto created: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activity_photos SET activity_id = NULL WHERE id = $1`, created.PhotoID); err != nil {
		t.Fatalf("detach legacy exact photo: %v", err)
	}

	targetActivityID := insertImporterPhotoTestActivity(t, svc.DB, userID)
	duplicate, err := svc.ProcessPhoto(ctx, userID, targetActivityID, body, PhotoMetadata{
		OriginalFilename: "target-exact.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto duplicate: %v", err)
	}
	if duplicate.Status != "duplicate_exact" {
		t.Fatalf("duplicate status = %q, want duplicate_exact", duplicate.Status)
	}
	if duplicate.ActivityID != targetActivityID {
		t.Fatalf("duplicate activity = %q, want %q", duplicate.ActivityID, targetActivityID)
	}
	var gotActivityID string
	if err := pool.QueryRow(ctx,
		`SELECT COALESCE(activity_id::text, '') FROM activity_photos WHERE id = $1`,
		created.PhotoID,
	).Scan(&gotActivityID); err != nil {
		t.Fatalf("select reattached activity: %v", err)
	}
	if gotActivityID != targetActivityID {
		t.Fatalf("stored activity_id = %q, want %q", gotActivityID, targetActivityID)
	}
}

func TestProcessPhotoExactDuplicateReattachHonorsInteractiveLimit(t *testing.T) {
	ctx := context.Background()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)

	body := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 60, G: 120, B: 200, A: 255}, 90)
	created, err := svc.ProcessPhoto(ctx, userID, activityID, body, PhotoMetadata{
		OriginalFilename: "legacy-limit.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto created: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activity_photos SET activity_id = NULL WHERE id = $1`, created.PhotoID); err != nil {
		t.Fatalf("detach legacy exact photo: %v", err)
	}

	targetActivityID := insertImporterPhotoTestActivity(t, svc.DB, userID)
	svc.ActivityPhotoCreateGuard = func(context.Context, string, string) (func(), error) {
		return nil, &ActivityPhotoLimitError{ActivityID: targetActivityID, Limit: 1, Current: 1}
	}
	_, err = svc.ProcessPhotoWithOptions(ctx, userID, targetActivityID, body, PhotoMetadata{
		OriginalFilename: "target-limit.jpg",
		ContentType:      "image/jpeg",
	}, PhotoProcessOptions{EnforceActivityPhotoLimit: true})
	if !errors.Is(err, ErrActivityPhotoLimitExceeded) {
		t.Fatalf("reattach err=%v, want ErrActivityPhotoLimitExceeded", err)
	}

	var gotActivityID string
	if err := pool.QueryRow(ctx,
		`SELECT COALESCE(activity_id::text, '') FROM activity_photos WHERE id = $1`,
		created.PhotoID,
	).Scan(&gotActivityID); err != nil {
		t.Fatalf("select activity_id: %v", err)
	}
	if gotActivityID != "" {
		t.Fatalf("activity_id after rejected reattach = %q, want empty", gotActivityID)
	}
}

func TestProcessPhotoPhashDuplicateIsUserWideAcrossJPEGAndPNG(t *testing.T) {
	ctx := context.Background()
	svc, pool, userID, activityA := newPhotoServiceStorageFixture(t)
	activityB := insertImporterPhotoTestActivity(t, svc.DB, userID)
	setPhotoPhashThreshold(t, pool, userID, 8)

	src := photoPatternImage(48, 48)
	first := encodeJPEGImage(t, src, 95)
	created, err := svc.ProcessPhoto(ctx, userID, activityA, first, PhotoMetadata{
		OriginalFilename: "activity-a.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto created: %v", err)
	}
	if created.Status != "created" {
		t.Fatalf("first ProcessPhoto status = %q, want created", created.Status)
	}

	second := encodePNGImage(t, src)
	duplicate, err := svc.ProcessPhoto(ctx, userID, activityB, second, PhotoMetadata{
		OriginalFilename: "activity-b.png",
		ContentType:      "image/png",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto png duplicate: %v", err)
	}
	if duplicate.Status != "duplicate_phash" {
		t.Fatalf("png duplicate status = %q, want duplicate_phash", duplicate.Status)
	}
	if got := activeMediaCount(t, pool, userID); got != 1 {
		t.Fatalf("active media user_files after user-wide phash duplicate = %d, want 1", got)
	}
	if got := activityPhotoRowCount(t, pool, userID); got != 1 {
		t.Fatalf("activity_photos rows after user-wide phash duplicate = %d, want 1", got)
	}
}

func TestProcessPhotoPhashDuplicateIsIsolatedAcrossUsers(t *testing.T) {
	ctx := context.Background()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
	otherUserID := insertImporterPhotoTestUser(t, pool)
	otherActivityID := insertImporterPhotoTestActivity(t, svc.DB, otherUserID)
	setPhotoPhashThreshold(t, pool, userID, 64)
	setPhotoPhashThreshold(t, pool, otherUserID, 64)

	src := photoPatternImage(48, 48)
	first := encodeJPEGImage(t, src, 95)
	created, err := svc.ProcessPhoto(ctx, userID, activityID, first, PhotoMetadata{
		OriginalFilename: "user-a.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto user A: %v", err)
	}

	second := encodePNGImage(t, src)
	other, err := svc.ProcessPhoto(ctx, otherUserID, otherActivityID, second, PhotoMetadata{
		OriginalFilename: "user-b.png",
		ContentType:      "image/png",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto user B: %v", err)
	}
	if created.Status != "created" || other.Status != "created" {
		t.Fatalf("statuses = %q/%q, want created/created", created.Status, other.Status)
	}
	if created.PhotoID == other.PhotoID {
		t.Fatalf("cross-user phash duplicate reused photo id %q", created.PhotoID)
	}
	if got := activityPhotoRowCount(t, pool, userID); got != 1 {
		t.Fatalf("user A activity_photos = %d, want 1", got)
	}
	if got := activityPhotoRowCount(t, pool, otherUserID); got != 1 {
		t.Fatalf("user B activity_photos = %d, want 1", got)
	}
}

func TestProcessPhotoIgnoresLegacyNullActivityPhashMatches(t *testing.T) {
	ctx := context.Background()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
	setPhotoPhashThreshold(t, pool, userID, 64)

	body := encodeJPEGImage(t, photoPatternImage(48, 48), 95)
	created, err := svc.ProcessPhoto(ctx, userID, activityID, body, PhotoMetadata{
		OriginalFilename: "legacy.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto created: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activity_photos SET activity_id = NULL WHERE id = $1`, created.PhotoID); err != nil {
		t.Fatalf("detach legacy photo: %v", err)
	}

	targetActivityID := insertImporterPhotoTestActivity(t, svc.DB, userID)
	reupload := encodePNGImage(t, photoPatternImage(48, 48))
	result, err := svc.ProcessPhoto(ctx, userID, targetActivityID, reupload, PhotoMetadata{
		OriginalFilename: "target.png",
		ContentType:      "image/png",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto reupload: %v", err)
	}
	if result.Status != "created" {
		t.Fatalf("reupload status = %q, want created", result.Status)
	}
	if result.ActivityID != targetActivityID {
		t.Fatalf("result activity = %q, want %q", result.ActivityID, targetActivityID)
	}
}

func TestProcessPhotoHigherResolutionFFmpegStillDuplicateReplacesJPEGOriginal(t *testing.T) {
	for _, tt := range []struct {
		name        string
		ext         string
		contentType string
	}{
		{name: "jxl", ext: ".jxl", contentType: "image/jxl"},
		{name: "avif", ext: ".avif", contentType: "image/avif"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
			setPhotoPhashThreshold(t, pool, userID, 64)

			small := encodeJPEGImage(t, photoPatternImage(24, 24), 95)
			created, err := svc.ProcessPhoto(ctx, userID, activityID, small, PhotoMetadata{
				OriginalFilename: "small.jpg",
				ContentType:      "image/jpeg",
			})
			if err != nil {
				t.Fatalf("ProcessPhoto created: %v", err)
			}
			if created.Status != "created" {
				t.Fatalf("first ProcessPhoto status = %q, want created", created.Status)
			}
			oldFileID := photoFileID(t, pool, created.PhotoID)

			largePNG := encodePNGImage(t, photoPatternImage(48, 48))
			large := encodeImageWithFFmpegOrSkip(t, largePNG, ".png", tt.ext)
			replaced, err := svc.ProcessPhoto(ctx, userID, activityID, large, PhotoMetadata{
				OriginalFilename: "large" + tt.ext,
				ContentType:      tt.contentType,
			})
			if err != nil {
				t.Fatalf("ProcessPhoto replacement: %v", err)
			}
			if replaced.Status != "replaced" {
				t.Fatalf("replacement status = %q, want replaced", replaced.Status)
			}

			newFileID := photoFileID(t, pool, created.PhotoID)
			if newFileID == "" || newFileID == oldFileID {
				t.Fatalf("replacement file_id = %q, old %q; want new file", newFileID, oldFileID)
			}
			assertUserFileStatus(t, pool, userID, oldFileID, "archived", newFileID)
			assertUserFileStatus(t, pool, userID, newFileID, "active", "")
			if got := fileHashForUserFile(t, pool, userID, newFileID); got != sha256Hex(large) {
				t.Fatalf("replacement active file hash = %q, want %q", got, sha256Hex(large))
			}

			var width, height int
			if err := pool.QueryRow(ctx,
				`SELECT COALESCE(width, 0), COALESCE(height, 0) FROM activity_photos WHERE id = $1`,
				created.PhotoID,
			).Scan(&width, &height); err != nil {
				t.Fatalf("select replacement dimensions: %v", err)
			}
			if width != 48 || height != 48 {
				t.Fatalf("replacement dimensions = %dx%d, want 48x48", width, height)
			}
		})
	}
}

func TestProcessPhotoPhashDuplicateAddsMissingExifWithoutWritingOriginal(t *testing.T) {
	ctx := context.Background()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
	setPhotoPhashThreshold(t, pool, userID, 64)

	takenAt := time.Date(2026, 5, 12, 10, 30, 0, 0, time.UTC)
	first := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 20, G: 180, B: 90, A: 255}, 80)
	created, err := svc.ProcessPhoto(ctx, userID, activityID, first, PhotoMetadata{
		OriginalFilename: "timestamp.jpg",
		ContentType:      "image/jpeg",
		TakenAt:          &takenAt,
	})
	if err != nil {
		t.Fatalf("ProcessPhoto created: %v", err)
	}
	if created.Status != "created" {
		t.Fatalf("first ProcessPhoto status = %q, want created", created.Status)
	}
	beforeFileID := photoFileID(t, pool, created.PhotoID)

	lat, lng := 47.1234, 11.5678
	second := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 20, G: 180, B: 90, A: 255}, 95)
	duplicate, err := svc.ProcessPhoto(ctx, userID, activityID, second, PhotoMetadata{
		OriginalFilename: "gps.jpg",
		ContentType:      "image/jpeg",
		Lat:              &lat,
		Lng:              &lng,
		LocationSource:   "exif",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto gps duplicate: %v", err)
	}
	if duplicate.Status != "duplicate_phash" {
		t.Fatalf("gps duplicate status = %q, want duplicate_phash", duplicate.Status)
	}
	if got := activeMediaCount(t, pool, userID); got != 1 {
		t.Fatalf("active media user_files after EXIF duplicate = %d, want 1", got)
	}
	if got := photoFileID(t, pool, created.PhotoID); got != beforeFileID {
		t.Fatalf("EXIF duplicate changed file_id from %q to %q", beforeFileID, got)
	}

	var gotTakenAt time.Time
	var gotLat, gotLng float64
	var source string
	if err := pool.QueryRow(ctx, `
		SELECT taken_at, lat, lng, COALESCE(location_source, '')
		FROM activity_photos WHERE id = $1 AND user_id = $2`,
		created.PhotoID, userID,
	).Scan(&gotTakenAt, &gotLat, &gotLng, &source); err != nil {
		t.Fatalf("select enriched photo metadata: %v", err)
	}
	if !gotTakenAt.Equal(takenAt) {
		t.Fatalf("taken_at = %s, want %s", gotTakenAt, takenAt)
	}
	if gotLat != lat || gotLng != lng {
		t.Fatalf("gps = (%f,%f), want (%f,%f)", gotLat, gotLng, lat, lng)
	}
	if source != "exif" {
		t.Fatalf("location_source = %q, want exif", source)
	}
}

func TestProcessPhotoPhashDuplicateAddsMissingTimestampWithoutOverwritingGps(t *testing.T) {
	ctx := context.Background()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
	setPhotoPhashThreshold(t, pool, userID, 64)

	lat, lng := 48.1111, 12.2222
	first := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 190, G: 90, B: 30, A: 255}, 80)
	created, err := svc.ProcessPhoto(ctx, userID, activityID, first, PhotoMetadata{
		OriginalFilename: "gps-first.jpg",
		ContentType:      "image/jpeg",
		Lat:              &lat,
		Lng:              &lng,
		LocationSource:   "exif",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto created: %v", err)
	}
	if created.Status != "created" {
		t.Fatalf("first ProcessPhoto status = %q, want created", created.Status)
	}

	takenAt := time.Date(2026, 5, 12, 12, 15, 0, 0, time.UTC)
	otherLat, otherLng := 49.3333, 13.4444
	second := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 190, G: 90, B: 30, A: 255}, 95)
	duplicate, err := svc.ProcessPhoto(ctx, userID, activityID, second, PhotoMetadata{
		OriginalFilename: "timestamp-second.jpg",
		ContentType:      "image/jpeg",
		TakenAt:          &takenAt,
		Lat:              &otherLat,
		Lng:              &otherLng,
		LocationSource:   "manual",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto timestamp duplicate: %v", err)
	}
	if duplicate.Status != "duplicate_phash" {
		t.Fatalf("timestamp duplicate status = %q, want duplicate_phash", duplicate.Status)
	}
	if got := activeMediaCount(t, pool, userID); got != 1 {
		t.Fatalf("active media user_files after timestamp duplicate = %d, want 1", got)
	}

	var gotTakenAt time.Time
	var gotLat, gotLng float64
	var source string
	if err := pool.QueryRow(ctx, `
		SELECT taken_at, lat, lng, COALESCE(location_source, '')
		FROM activity_photos WHERE id = $1 AND user_id = $2`,
		created.PhotoID, userID,
	).Scan(&gotTakenAt, &gotLat, &gotLng, &source); err != nil {
		t.Fatalf("select enriched photo metadata: %v", err)
	}
	if !gotTakenAt.Equal(takenAt) {
		t.Fatalf("taken_at = %s, want %s", gotTakenAt, takenAt)
	}
	if gotLat != lat || gotLng != lng {
		t.Fatalf("gps was overwritten to (%f,%f), want original (%f,%f)", gotLat, gotLng, lat, lng)
	}
	if source != "exif" {
		t.Fatalf("location_source = %q, want original exif", source)
	}
}

func TestProcessPhotoPhashDuplicateAddsMissingLngAndLocationSource(t *testing.T) {
	ctx := context.Background()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
	setPhotoPhashThreshold(t, pool, userID, 64)

	lat := 48.1111
	first := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 110, G: 90, B: 180, A: 255}, 80)
	created, err := svc.ProcessPhoto(ctx, userID, activityID, first, PhotoMetadata{
		OriginalFilename: "lat-first.jpg",
		ContentType:      "image/jpeg",
		Lat:              &lat,
	})
	if err != nil {
		t.Fatalf("ProcessPhoto created: %v", err)
	}

	otherLat, lng := 49.9999, 12.2222
	second := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 110, G: 90, B: 180, A: 255}, 95)
	duplicate, err := svc.ProcessPhoto(ctx, userID, activityID, second, PhotoMetadata{
		OriginalFilename: "lng-source-second.jpg",
		ContentType:      "image/jpeg",
		Lat:              &otherLat,
		Lng:              &lng,
		LocationSource:   "exif",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto lng/source duplicate: %v", err)
	}
	if duplicate.Status != "duplicate_phash" {
		t.Fatalf("duplicate status = %q, want duplicate_phash", duplicate.Status)
	}
	if got := activeMediaCount(t, pool, userID); got != 1 {
		t.Fatalf("active media user_files after lng/source duplicate = %d, want 1", got)
	}

	var gotLat, gotLng float64
	var source string
	if err := pool.QueryRow(ctx, `
		SELECT lat, lng, COALESCE(location_source, '')
		FROM activity_photos
		WHERE id = $1 AND user_id = $2`,
		created.PhotoID, userID,
	).Scan(&gotLat, &gotLng, &source); err != nil {
		t.Fatalf("select enriched photo metadata: %v", err)
	}
	if gotLat != lat {
		t.Fatalf("lat was overwritten to %f, want original %f", gotLat, lat)
	}
	if gotLng != lng {
		t.Fatalf("lng = %f, want %f", gotLng, lng)
	}
	if source != "exif" {
		t.Fatalf("location_source = %q, want exif", source)
	}
}

func TestResolveQueuedPhotoPreservesQueuedExifMetadata(t *testing.T) {
	ctx := context.Background()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)

	takenAt := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
	lat, lng := 47.123, 11.456
	body := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 20, G: 140, B: 90, A: 255}, 90)

	queued, err := svc.ProcessOrphanPhoto(ctx, userID, body, PhotoMetadata{
		OriginalFilename: "queued-exif.jpg",
		ContentType:      "image/jpeg",
		TakenAt:          &takenAt,
		Lat:              &lat,
		Lng:              &lng,
		LocationSource:   "exif",
	})
	if err != nil {
		t.Fatalf("ProcessOrphanPhoto queued: %v", err)
	}
	if queued.Status != "queued" {
		t.Fatalf("orphan status = %q, want queued", queued.Status)
	}

	item, err := svc.DB.GetImportQueueItem(ctx, queued.QueueEntryID, userID)
	if err != nil {
		t.Fatalf("get queued item: %v", err)
	}
	if item.StorageBackend == nil || *item.StorageBackend != "local" {
		t.Fatalf("storage_backend = %v, want local", item.StorageBackend)
	}
	if item.StoragePath == nil || *item.StoragePath == "" {
		t.Fatalf("storage_path = %v, want real ShadowFS storage path", item.StoragePath)
	}
	if item.Metadata["taken_at"] == "" || item.Metadata["lat"] == nil || item.Metadata["lng"] == nil || item.Metadata["location_source"] != "exif" {
		t.Fatalf("queue metadata missing EXIF fields: %#v", item.Metadata)
	}

	resolved, err := svc.ResolveQueuedPhoto(ctx, userID, queued.QueueEntryID, activityID)
	if err != nil {
		t.Fatalf("ResolveQueuedPhoto: %v", err)
	}
	if resolved.Status != "created" {
		t.Fatalf("resolve status = %q, want created", resolved.Status)
	}

	var gotTakenAt time.Time
	var gotLat, gotLng float64
	var source string
	if err := pool.QueryRow(ctx, `
		SELECT taken_at, lat, lng, COALESCE(location_source, '')
		FROM activity_photos
		WHERE id = $1`,
		resolved.PhotoID,
	).Scan(&gotTakenAt, &gotLat, &gotLng, &source); err != nil {
		t.Fatalf("select resolved photo metadata: %v", err)
	}
	if !gotTakenAt.Equal(takenAt) {
		t.Fatalf("taken_at = %s, want %s", gotTakenAt, takenAt)
	}
	if gotLat != lat || gotLng != lng {
		t.Fatalf("gps = (%f,%f), want (%f,%f)", gotLat, gotLng, lat, lng)
	}
	if source != "exif" {
		t.Fatalf("location_source = %q, want exif", source)
	}

	item, err = svc.DB.GetImportQueueItem(ctx, queued.QueueEntryID, userID)
	if err != nil {
		t.Fatalf("get resolved item: %v", err)
	}
	if item.Status != "resolved" {
		t.Fatalf("queue status = %q, want resolved", item.Status)
	}
	if activeQueuedMediaCount(t, pool, userID) != 0 {
		t.Fatalf("queued media files still active after resolve")
	}
}

func TestProcessPhotoQueuedOrphanUsesShadowFSStorageMetadata(t *testing.T) {
	ctx := context.Background()
	svc, _, userID, _ := newPhotoServiceStorageFixture(t)

	data := jpegPhotoTestBytes(t, 32, 32, color.RGBA{R: 40, G: 80, B: 160, A: 255}, 90)
	result, err := svc.ProcessOrphanPhoto(ctx, userID, data, PhotoMetadata{
		OriginalFilename: "synthetic-orphan-photo.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessOrphanPhoto: %v", err)
	}
	if result.Status != "queued" {
		t.Fatalf("status = %q, want queued", result.Status)
	}

	item, err := svc.DB.GetImportQueueItem(ctx, result.QueueEntryID, userID)
	if err != nil {
		t.Fatalf("GetImportQueueItem: %v", err)
	}
	if item.StorageBackend == nil || *item.StorageBackend != "local" {
		t.Fatalf("storage_backend = %v, want real ShadowFS backend local", item.StorageBackend)
	}
	if item.StoragePath == nil || *item.StoragePath == "" {
		t.Fatalf("storage_path = %v, want real ShadowFS storage path", item.StoragePath)
	}
	if _, ok := item.Metadata["file_store_id"].(string); !ok {
		t.Fatalf("metadata.file_store_id missing: %#v", item.Metadata)
	}
}

func TestProcessPhotoQueuedOrphanUsesS3ShadowFSStorageMetadata(t *testing.T) {
	ctx := context.Background()
	svc, pool, userID, _ := newPhotoServiceStorageFixtureForTarget(t, "s3")

	data := jpegPhotoTestBytes(t, 32, 32, color.RGBA{R: 160, G: 80, B: 40, A: 255}, 90)
	result, err := svc.ProcessOrphanPhoto(ctx, userID, data, PhotoMetadata{
		OriginalFilename: "synthetic-orphan-s3-photo.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessOrphanPhoto: %v", err)
	}
	if result.Status != "queued" {
		t.Fatalf("status = %q, want queued", result.Status)
	}

	item, err := svc.DB.GetImportQueueItem(ctx, result.QueueEntryID, userID)
	if err != nil {
		t.Fatalf("GetImportQueueItem: %v", err)
	}
	if item.StorageBackend == nil || *item.StorageBackend != "s3" {
		t.Fatalf("storage_backend = %v, want real ShadowFS backend s3", item.StorageBackend)
	}
	if item.StoragePath == nil || !strings.HasPrefix(*item.StoragePath, userID+"/media/") {
		t.Fatalf("storage_path = %v, want s3 ShadowFS media key", item.StoragePath)
	}
	if _, ok := item.Metadata["file_store_id"].(string); !ok {
		t.Fatalf("metadata.file_store_id missing: %#v", item.Metadata)
	}
	if item.Metadata["storage_backend"] != "s3" {
		t.Fatalf("metadata.storage_backend = %#v, want s3", item.Metadata["storage_backend"])
	}
	if item.Metadata["storage_path"] != *item.StoragePath {
		t.Fatalf("metadata.storage_path = %#v, want %q", item.Metadata["storage_path"], *item.StoragePath)
	}

	var rowBackend, rowPath string
	if err := pool.QueryRow(ctx,
		`SELECT storage_backend, storage_path FROM user_files WHERE id = $1 AND user_id = $2`,
		item.Metadata["file_store_id"], userID,
	).Scan(&rowBackend, &rowPath); err != nil {
		t.Fatalf("select user_files storage metadata: %v", err)
	}
	if rowBackend != *item.StorageBackend || rowPath != *item.StoragePath {
		t.Fatalf("queue metadata (%s, %s) != user_files metadata (%s, %s)",
			*item.StorageBackend, *item.StoragePath, rowBackend, rowPath)
	}
}

func TestResolveQueuedPhotoCleansAssignedPhotoWhenQueueResolveFails(t *testing.T) {
	ctx := context.Background()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)

	body := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 210, G: 120, B: 40, A: 255}, 90)
	queued, err := svc.ProcessOrphanPhoto(ctx, userID, body, PhotoMetadata{
		OriginalFilename: "resolve-fail.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessOrphanPhoto queued: %v", err)
	}

	installFailingImportQueueResolveTrigger(t, pool, queued.QueueEntryID)
	_, err = svc.ResolveQueuedPhoto(ctx, userID, queued.QueueEntryID, activityID)
	if err == nil {
		t.Fatal("ResolveQueuedPhoto err = nil, want resolve failure")
	}

	item, itemErr := svc.DB.GetImportQueueItem(ctx, queued.QueueEntryID, userID)
	if itemErr != nil {
		t.Fatalf("get failed queue item: %v", itemErr)
	}
	if item.Status != "pending" {
		t.Fatalf("queue status after failed resolve = %q, want pending", item.Status)
	}
	if got := activeQueuedMediaCount(t, pool, userID); got != 1 {
		t.Fatalf("active queued media after failed resolve = %d, want 1", got)
	}
	if got := activeMediaCount(t, pool, userID); got != 1 {
		t.Fatalf("all active media after failed resolve = %d, want only queued original", got)
	}
	if got := activityPhotoRowCount(t, pool, userID); got != 0 {
		t.Fatalf("activity_photos rows after failed resolve = %d, want 0", got)
	}
}

func TestResolveQueuedPhotoRestoresExactDuplicateReattachWhenQueueResolveFails(t *testing.T) {
	ctx := context.Background()
	svc, pool, userID, sourceActivityID := newPhotoServiceStorageFixture(t)
	targetActivityID := insertImporterPhotoTestActivity(t, svc.DB, userID)

	body := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 120, G: 160, B: 70, A: 255}, 90)
	created, err := svc.ProcessPhoto(ctx, userID, sourceActivityID, body, PhotoMetadata{
		OriginalFilename: "legacy-queued-exact.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto legacy exact: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activity_photos SET activity_id = NULL WHERE id = $1`, created.PhotoID); err != nil {
		t.Fatalf("detach legacy exact photo: %v", err)
	}

	queued, err := svc.ProcessOrphanPhoto(ctx, userID, body, PhotoMetadata{
		OriginalFilename: "queued-exact-duplicate.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessOrphanPhoto queued exact duplicate: %v", err)
	}
	installFailingImportQueueResolveTrigger(t, pool, queued.QueueEntryID)

	_, err = svc.ResolveQueuedPhoto(ctx, userID, queued.QueueEntryID, targetActivityID)
	if err == nil {
		t.Fatal("ResolveQueuedPhoto err = nil, want resolve failure")
	}

	var gotActivityID string
	if err := pool.QueryRow(ctx,
		`SELECT COALESCE(activity_id::text, '') FROM activity_photos WHERE id = $1`,
		created.PhotoID,
	).Scan(&gotActivityID); err != nil {
		t.Fatalf("select restored exact duplicate activity_id: %v", err)
	}
	if gotActivityID != "" {
		t.Fatalf("activity_id after failed exact duplicate resolve = %q, want empty", gotActivityID)
	}
	if got := activityPhotoRowCount(t, pool, userID); got != 1 {
		t.Fatalf("activity_photos rows after failed exact duplicate resolve = %d, want 1", got)
	}
	if got := activeMediaCount(t, pool, userID); got != 2 {
		t.Fatalf("active media after failed exact duplicate resolve = %d, want existing original + queued original", got)
	}
}

func TestResolveQueuedPhotoRestoresDuplicateEnrichmentWhenQueueResolveFails(t *testing.T) {
	ctx := context.Background()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
	setPhotoPhashThreshold(t, pool, userID, 64)

	lat := 48.1111
	first := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 120, G: 80, B: 180, A: 255}, 85)
	created, err := svc.ProcessPhoto(ctx, userID, activityID, first, PhotoMetadata{
		OriginalFilename: "existing.jpg",
		ContentType:      "image/jpeg",
		Lat:              &lat,
	})
	if err != nil {
		t.Fatalf("ProcessPhoto created: %v", err)
	}

	lng := 12.2222
	second := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 120, G: 80, B: 180, A: 255}, 95)
	queued, err := svc.ProcessOrphanPhoto(ctx, userID, second, PhotoMetadata{
		OriginalFilename: "queued-duplicate.jpg",
		ContentType:      "image/jpeg",
		Lng:              &lng,
		LocationSource:   "exif",
	})
	if err != nil {
		t.Fatalf("ProcessOrphanPhoto queued duplicate: %v", err)
	}
	installFailingImportQueueResolveTrigger(t, pool, queued.QueueEntryID)

	_, err = svc.ResolveQueuedPhoto(ctx, userID, queued.QueueEntryID, activityID)
	if err == nil {
		t.Fatal("ResolveQueuedPhoto err = nil, want resolve failure")
	}

	var gotLat *float64
	var gotLng *float64
	var gotSource *string
	if err := pool.QueryRow(ctx, `
		SELECT lat, lng, location_source
		FROM activity_photos
		WHERE id = $1 AND user_id = $2`,
		created.PhotoID, userID,
	).Scan(&gotLat, &gotLng, &gotSource); err != nil {
		t.Fatalf("select restored duplicate metadata: %v", err)
	}
	if gotLat == nil || *gotLat != lat {
		t.Fatalf("lat = %v, want %f", gotLat, lat)
	}
	if gotLng != nil {
		t.Fatalf("lng survived failed queue resolve = %v, want nil", *gotLng)
	}
	if gotSource != nil {
		t.Fatalf("location_source survived failed queue resolve = %q, want nil", *gotSource)
	}
}

func TestResolveQueuedPhotoRestoresReplacementWhenQueueResolveFails(t *testing.T) {
	for _, tc := range []struct {
		name          string
		keepVersions  int
		changeQueue   string
		wantQueue     string
		wantRejection string
	}{
		{"zero_retention", 0, "", "pending", "forced queue resolve failure"},
		{"keep_version", 1, "", "pending", "forced queue resolve failure"},
		{"dismissed_before_acknowledgement", 0, "dismissed", "dismissed", "photo queue item is no longer pending"},
		{"deleted_before_acknowledgement", 0, "deleted", "missing", "photo queue item is no longer pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			svc, pool, userID, activityID := newPhotoServiceStorageFixtureWithRetention(t, "local", tc.keepVersions)
			setPhotoPhashThreshold(t, pool, userID, 64)

			small := encodeJPEGImage(t, photoPatternImage(2600, 2600), 90)
			created, err := svc.ProcessPhoto(ctx, userID, activityID, small, PhotoMetadata{
				OriginalFilename: "existing-small.jpg", ContentType: "image/jpeg",
			})
			if err != nil {
				t.Fatalf("ProcessPhoto created: %v", err)
			}
			oldFileID := photoFileID(t, pool, created.PhotoID)
			originals := map[string][]byte{oldFileID: small}
			for _, typ := range []string{"thumb", "preview"} {
				id := activePhotoDerivedFileID(t, pool, userID, created.PhotoID, typ)
				originals[id] = readQueuedPhotoFixtureFile(t, svc.ShadowFS, userID, id)
			}
			revision := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
			if _, err := pool.Exec(ctx, `UPDATE user_files SET updated_at=$1 WHERE id=$2 AND user_id=$3`, revision, oldFileID, userID); err != nil {
				t.Fatalf("set original fixture revision: %v", err)
			}
			if _, err := pool.Exec(ctx, `UPDATE activity_photos SET clip_embedding_error='embedding_failed',
				clip_embedding_error_file_id=$1, clip_embedding_error_file_updated_at=$2
				WHERE id=$3 AND user_id=$4`, oldFileID, revision, created.PhotoID, userID); err != nil {
				t.Fatalf("set original terminal state: %v", err)
			}

			large := encodeJPEGImage(t, photoPatternImage(2800, 2800), 90)
			queued, err := svc.ProcessOrphanPhoto(ctx, userID, large, PhotoMetadata{
				OriginalFilename: "queued-large.jpg", ContentType: "image/jpeg",
			})
			if err != nil {
				t.Fatalf("ProcessOrphanPhoto queued replacement: %v", err)
			}
			queueChanges := 0
			if tc.changeQueue == "" {
				installFailingImportQueueResolveTrigger(t, pool, queued.QueueEntryID)
			} else {
				// Use the existing storage observer to order the two normal
				// operations without a timed race or relying on goroutine scheduling.
				svc.ShadowFS = &photoReplacementStorageObserver{ShadowFS: svc.ShadowFS, afterPut: func(entry shadowfs.FileEntry, _ shadowfs.FileRecord) {
					if entry.FileType != "media" || queueChanges != 0 {
						return
					}
					queueChanges++
					var err error
					if tc.changeQueue == "deleted" {
						err = svc.DB.DeleteImportQueueItem(ctx, queued.QueueEntryID, userID)
					} else {
						err = svc.DB.UpdateImportQueueStatus(ctx, queued.QueueEntryID, userID, "dismissed", nil)
					}
					if err != nil {
						t.Fatalf("transition own fixture queue item: %v", err)
					}
				}}
			}
			publisher := &recordingPhotoEmbedPublisher{}
			svc.PhotoEmbedPublisher = publisher
			_, err = svc.ResolveQueuedPhoto(ctx, userID, queued.QueueEntryID, activityID)
			if tc.changeQueue != "" && queueChanges != 1 {
				t.Fatal("fixture did not transition the queue item during replacement")
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantRejection) {
				t.Fatalf("ResolveQueuedPhoto error = %v, want %q", err, tc.wantRejection)
			}

			if currentFileID := photoFileID(t, pool, created.PhotoID); currentFileID != oldFileID {
				t.Fatalf("photo file_id after failed queue replacement = %q, want original %q", currentFileID, oldFileID)
			}
			var terminalRevisionPreserved bool
			if err := pool.QueryRow(ctx, `SELECT COALESCE(ap.clip_embedding_error='embedding_failed'
				AND ap.clip_embedding_error_file_id=uf.id AND ap.clip_embedding_error_file_updated_at=uf.updated_at
				AND uf.updated_at=$1, false)
				FROM activity_photos ap JOIN user_files uf ON uf.id=ap.file_id AND uf.user_id=ap.user_id
				WHERE ap.id=$2 AND ap.user_id=$3`, revision, created.PhotoID, userID).Scan(&terminalRevisionPreserved); err != nil {
				t.Errorf("select restored embedding source revision: %v", err)
			} else if !terminalRevisionPreserved {
				t.Error("rollback did not restore the failed embedding on its original source revision")
			}
			for id, before := range originals {
				assertUserFileStatus(t, pool, userID, id, "active", "")
				if !bytes.Equal(readQueuedPhotoFixtureFile(t, svc.ShadowFS, userID, id), before) {
					t.Errorf("rollback changed bytes for file %s", id)
				}
			}
			var queueState string
			if err := pool.QueryRow(ctx, `SELECT COALESCE((SELECT status FROM import_queue WHERE id=$1 AND user_id=$2), 'missing')`,
				queued.QueueEntryID, userID).Scan(&queueState); err != nil || queueState != tc.wantQueue {
				t.Errorf("queue state = %q, want %q: %v", queueState, tc.wantQueue, err)
			}
			// Only a discard is remembered, also when it interrupts the assignment.
			assertIgnoredPhotos(t, svc, userID, queueChanges)
			if got := activeMediaCount(t, pool, userID); got != 2 {
				t.Errorf("active media after rollback = %d, want existing and queued originals", got)
			}
			if got := activityPhotoRowCount(t, pool, userID); got != 1 {
				t.Errorf("activity photos after rollback = %d, want only the original row", got)
			}
			if len(publisher.events) != 0 {
				t.Error("failed queue replacement published an embedding event")
			}
		})
	}
}

func TestResolveQueuedPhotoReplacementFinishesAfterAcknowledgement(t *testing.T) {
	ctx := context.Background()
	svc, pool, userID, activityID := newPhotoServiceStorageFixtureWithRetention(t, "local", 0)
	setPhotoPhashThreshold(t, pool, userID, 64)
	created, err := svc.ProcessPhoto(ctx, userID, activityID, encodeJPEGImage(t, photoPatternImage(120, 120), 90), PhotoMetadata{
		OriginalFilename: "ack-small.jpg", ContentType: "image/jpeg",
	})
	if err != nil {
		t.Fatal(err)
	}
	oldFileID := photoFileID(t, pool, created.PhotoID)
	large := encodeJPEGImage(t, photoPatternImage(240, 240), 90)
	queued, err := svc.ProcessOrphanPhoto(ctx, userID, large, PhotoMetadata{
		OriginalFilename: "ack-large.jpg", ContentType: "image/jpeg",
	})
	if err != nil {
		t.Fatal(err)
	}
	publisher := &recordingPhotoEmbedPublisher{beforePublish: func() {
		item, err := svc.DB.GetImportQueueItem(ctx, queued.QueueEntryID, userID)
		if err != nil || item == nil || item.Status != "resolved" {
			t.Errorf("publication requires committed queue resolution: %v, %v", item, err)
		}
	}}
	svc.PhotoEmbedPublisher = publisher
	replaced, err := svc.ResolveQueuedPhoto(ctx, userID, queued.QueueEntryID, activityID)
	if err != nil || replaced == nil || replaced.Status != "replaced" || replaced.PhotoID != created.PhotoID {
		t.Fatalf("queued replacement: %v, %v", replaced, err)
	}
	newFileID := photoFileID(t, pool, created.PhotoID)
	if newFileID == oldFileID || !bytes.Equal(readQueuedPhotoFixtureFile(t, svc.ShadowFS, userID, newFileID), large) {
		t.Fatal("resolved replacement did not keep the new original")
	}
	var oldExists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM user_files WHERE id=$1 AND user_id=$2)`, oldFileID, userID).Scan(&oldExists); err != nil || oldExists {
		t.Fatalf("zero retention must retire the old original after acknowledgement: exists=%t, err=%v", oldExists, err)
	}
	if len(publisher.events) != 1 || publisher.events[0].FileID != newFileID {
		t.Fatalf("replacement must publish exactly one event for its current file, got %v", publisher.events)
	}
}

func readQueuedPhotoFixtureFile(t *testing.T, fs shadowfs.ShadowFS, userID, fileID string) []byte {
	t.Helper()
	r, err := fs.Get(context.Background(), userID, fileID)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestResolveQueuedPhotoNetsQueuedFileForQuota(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	userID := insertImporterPhotoTestUser(t, pool)
	activityID := insertImporterPhotoTestActivity(t, db, userID)
	body := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 90, G: 120, B: 210, A: 255}, 90)
	dir := t.TempDir()
	fs := shadowfs.NewUnifiedShadowFS(pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 1, int64(len(body)+1), "", "", "")
	svc := NewService(db, fs, nil)

	queued, err := svc.ProcessOrphanPhoto(ctx, userID, body, PhotoMetadata{
		OriginalFilename: "quota-queued.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessOrphanPhoto queued: %v", err)
	}

	resolved, err := svc.ResolveQueuedPhotoWithOptions(ctx, userID, queued.QueueEntryID, activityID, PhotoProcessOptions{
		EnforceActivityPhotoLimit: true,
	})
	if err != nil {
		t.Fatalf("ResolveQueuedPhoto should net queued file before quota check: %v", err)
	}
	if resolved.Status != "created" {
		t.Fatalf("resolve status = %q, want created", resolved.Status)
	}
	if got := activeQueuedMediaCount(t, pool, userID); got != 0 {
		t.Fatalf("queued media files still active after resolve = %d", got)
	}
	if got := activeMediaCount(t, pool, userID); got != 1 {
		t.Fatalf("active media after resolve = %d, want 1", got)
	}
}

func TestProcessOrphanPhotoMatchesActivityByExifTime(t *testing.T) {
	ctx := context.Background()
	svc, _, userID, activityID := newPhotoServiceStorageFixture(t)

	takenAt := time.Now().UTC().Truncate(time.Second)
	body := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 90, G: 20, B: 180, A: 255}, 90)
	result, err := svc.ProcessOrphanPhoto(ctx, userID, body, PhotoMetadata{
		OriginalFilename: "matched.jpg",
		ContentType:      "image/jpeg",
		TakenAt:          &takenAt,
	})
	if err != nil {
		t.Fatalf("ProcessOrphanPhoto: %v", err)
	}
	if result.Status != "matched" {
		t.Fatalf("orphan status = %q, want matched", result.Status)
	}
	if result.ActivityID != activityID {
		t.Fatalf("matched activity = %q, want %q", result.ActivityID, activityID)
	}
}

func TestProcessOrphanPhotoAsksOnlyOnce(t *testing.T) {
	ctx := t.Context()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
	otherUserID := insertImporterPhotoTestUser(t, pool)
	body := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 10, G: 120, B: 60, A: 255}, 90)
	process := func(user, want string) *OrphanResult {
		t.Helper()
		result, err := svc.ProcessOrphanPhoto(ctx, user, body, PhotoMetadata{OriginalFilename: "again.jpg", ContentType: "image/jpeg"})
		if err != nil || result.Status != want {
			t.Fatalf("result = %+v, error %v, want %s", result, err, want)
		}
		return result
	}
	queued := process(userID, "queued")
	process(userID, "duplicate")
	process(otherUserID, "queued")

	if _, err := svc.ResolveQueuedPhoto(ctx, userID, queued.QueueEntryID, activityID); err != nil {
		t.Fatal(err)
	}
	process(userID, "duplicate")
}

func TestDiscardedPhotoIsNotQueuedAgain(t *testing.T) {
	ctx := t.Context()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
	otherUserID := insertImporterPhotoTestUser(t, pool)
	body := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 10, G: 120, B: 60, A: 255}, 90)
	process := func(user, want string) *OrphanResult {
		t.Helper()
		result, err := svc.ProcessOrphanPhoto(ctx, user, body, PhotoMetadata{OriginalFilename: "again.jpg", ContentType: "image/jpeg"})
		if err != nil || result.Status != want {
			t.Fatalf("result = %+v, error %v, want %s", result, err, want)
		}
		return result
	}
	discard := func() {
		t.Helper()
		if err := svc.DB.DeleteImportQueueItem(ctx, process(userID, "queued").QueueEntryID, userID); err != nil {
			t.Fatal(err)
		}
	}
	ignored := func(want int) {
		t.Helper()
		assertIgnoredPhotos(t, svc, userID, want)
	}

	discard()
	ignored(1)
	process(userID, "duplicate")

	other := process(otherUserID, "queued")
	if err := svc.DB.DeleteImportQueueItem(ctx, other.QueueEntryID, userID); err != nil {
		t.Fatal(err)
	}
	process(otherUserID, "duplicate") // still queued: another account cannot discard it
	ignored(1)

	if err := svc.DB.ClearIgnoredImportPhotos(ctx, userID); err != nil {
		t.Fatal(err)
	}
	discard()
	ignored(1)

	// Adding the photo to an activity still works and ends the discard, so
	// the import asks again once the photo is gone.
	photo, err := svc.ProcessPhoto(ctx, userID, activityID, body, PhotoMetadata{OriginalFilename: "again.jpg", ContentType: "image/jpeg"})
	if err != nil || photo.Status != "created" {
		t.Fatalf("upload = %+v, error %v", photo, err)
	}
	ignored(0)
	if _, err := pool.Exec(ctx, `DELETE FROM activity_photos WHERE id = $1`, photo.PhotoID); err != nil {
		t.Fatal(err)
	}
	dismissed := process(userID, "queued")
	if err := svc.DB.UpdateImportQueueStatus(ctx, dismissed.QueueEntryID, userID, "dismissed", nil); err != nil {
		t.Fatal(err)
	}
	process(userID, "duplicate")
}

func TestDiscardedPhotoStillFindsItsActivity(t *testing.T) {
	ctx := t.Context()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
	body := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 40, G: 20, B: 160, A: 255}, 90)
	meta := PhotoMetadata{OriginalFilename: "later.jpg", ContentType: "image/jpeg"}
	queued, err := svc.ProcessOrphanPhoto(ctx, userID, body, meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.DB.DeleteImportQueueItem(ctx, queued.QueueEntryID, userID); err != nil {
		t.Fatal(err)
	}
	var startedAt time.Time
	if err := pool.QueryRow(ctx, `SELECT started_at FROM activities WHERE id = $1`, activityID).Scan(&startedAt); err != nil {
		t.Fatal(err)
	}
	assertIgnoredPhotos(t, svc, userID, 1)
	meta.TakenAt = &startedAt
	result, err := svc.ProcessOrphanPhoto(ctx, userID, body, meta)
	if err != nil || result.Status != "matched" || result.ActivityID != activityID {
		t.Fatalf("result = %+v, error %v, want the photo on its activity", result, err)
	}
	assertIgnoredPhotos(t, svc, userID, 0)
}

// The queue still asks about a photo that reached its activity another way. A
// discard there counts once the photo is no longer stored.
func TestDiscardedEntryOfStoredPhoto(t *testing.T) {
	ctx := t.Context()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
	body := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 200, G: 20, B: 90, A: 255}, 90)
	meta := PhotoMetadata{OriginalFilename: "both.jpg", ContentType: "image/jpeg"}
	queued, err := svc.ProcessOrphanPhoto(ctx, userID, body, meta)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := svc.ProcessPhoto(ctx, userID, activityID, body, meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.DB.DeleteImportQueueItem(ctx, queued.QueueEntryID, userID); err != nil {
		t.Fatal(err)
	}
	assertIgnoredPhotos(t, svc, userID, 0)
	if _, err := pool.Exec(ctx, `DELETE FROM activity_photos WHERE id = $1`, stored.PhotoID); err != nil {
		t.Fatal(err)
	}
	assertIgnoredPhotos(t, svc, userID, 1)
}

// The new photo row exists already when its thumbnail is written.
func TestDiscardUndoesRunningAssignment(t *testing.T) {
	ctx := t.Context()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
	body := encodeJPEGImage(t, photoPatternImage(400, 400), 90)
	meta := PhotoMetadata{OriginalFilename: "undone.jpg", ContentType: "image/jpeg"}
	queued, err := svc.ProcessOrphanPhoto(ctx, userID, body, meta)
	if err != nil {
		t.Fatal(err)
	}
	discards := 0
	svc.ShadowFS = &photoReplacementStorageObserver{ShadowFS: svc.ShadowFS, afterPut: func(entry shadowfs.FileEntry, _ shadowfs.FileRecord) {
		if entry.FileType != "thumb" || discards != 0 {
			return
		}
		discards++
		if err := svc.DB.DeleteImportQueueItem(ctx, queued.QueueEntryID, userID); err != nil {
			t.Error(err)
		}
	}}
	if _, err := svc.ResolveQueuedPhoto(ctx, userID, queued.QueueEntryID, activityID); err == nil || discards != 1 {
		t.Fatalf("assignment error = %v after %d discards, want an undone assignment", err, discards)
	}
	if got := activityPhotoRowCount(t, pool, userID); got != 0 {
		t.Fatalf("activity photos = %d, want 0", got)
	}
	assertIgnoredPhotos(t, svc, userID, 1)
}

func assertIgnoredPhotos(t *testing.T, svc *Service, userID string, want int) {
	t.Helper()
	if got, err := svc.DB.CountIgnoredImportPhotos(t.Context(), userID); err != nil || got != want {
		t.Fatalf("ignored photos = %d, error %v, want %d", got, err, want)
	}
}

// Of two nearly identical photos only the larger one is kept. The import must
// not ask about the other one again, whichever was assigned first.
func TestNearlyIdenticalPhotoIsNotQueuedAgain(t *testing.T) {
	small := encodeJPEGImage(t, photoPatternImage(300, 300), 90)
	large := encodeJPEGImage(t, photoPatternImage(600, 600), 90)
	for name, order := range map[string][2][]byte{
		"smaller_photo_last":  {large, small},
		"smaller_photo_first": {small, large},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
			setPhotoPhashThreshold(t, pool, userID, 64)
			meta := PhotoMetadata{OriginalFilename: "similar.jpg", ContentType: "image/jpeg"}
			for _, body := range order {
				queued, err := svc.ProcessOrphanPhoto(ctx, userID, body, meta)
				if err != nil || queued.Status != "queued" {
					t.Fatalf("first import = %+v, error %v", queued, err)
				}
				if _, err := svc.ResolveQueuedPhoto(ctx, userID, queued.QueueEntryID, activityID); err != nil {
					t.Fatal(err)
				}
			}
			for _, body := range order {
				if again, err := svc.ProcessOrphanPhoto(ctx, userID, body, meta); err != nil || again.Status != "duplicate" {
					t.Fatalf("second import = %+v, error %v, want duplicate", again, err)
				}
			}
			assertIgnoredPhotos(t, svc, userID, 1)
			// An upload that is not stored either does not bring the question back.
			if again, err := svc.ProcessPhoto(ctx, userID, activityID, small, meta); err != nil || again.Status != "duplicate_phash" {
				t.Fatalf("upload = %+v, error %v, want duplicate_phash", again, err)
			}
			assertIgnoredPhotos(t, svc, userID, 1)
		})
	}
}

// An upload can replace a photo from the import queue. The user has already
// placed the smaller one.
func TestPhotoReplacedByUploadIsNotQueuedAgain(t *testing.T) {
	ctx := t.Context()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
	setPhotoPhashThreshold(t, pool, userID, 64)
	small := encodeJPEGImage(t, photoPatternImage(300, 300), 90)
	meta := PhotoMetadata{OriginalFilename: "similar.jpg", ContentType: "image/jpeg"}
	queued, err := svc.ProcessOrphanPhoto(ctx, userID, small, meta)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ResolveQueuedPhoto(ctx, userID, queued.QueueEntryID, activityID); err != nil {
		t.Fatal(err)
	}
	uploaded, err := svc.ProcessPhoto(ctx, userID, activityID, encodeJPEGImage(t, photoPatternImage(600, 600), 90), meta)
	if err != nil || uploaded.Status != "replaced" {
		t.Fatalf("upload = %+v, error %v, want replaced", uploaded, err)
	}
	if again, err := svc.ProcessOrphanPhoto(ctx, userID, small, meta); err != nil || again.Status != "duplicate" {
		t.Fatalf("second import = %+v, error %v, want duplicate", again, err)
	}
}

// Two different photos can have the same preview. Each entry has a file of its own.
func TestQueuedPhotosWithEqualPreviewsKeepTheirOwn(t *testing.T) {
	for _, target := range []string{"local", "s3"} {
		t.Run(target, func(t *testing.T) {
			svc, pool, userID, _ := newPhotoServiceStorageFixtureForTarget(t, target)
			body := jpegPhotoTestBytes(t, 300, 300, color.RGBA{R: 90, G: 20, B: 60, A: 255}, 90)
			previews := map[string]bool{}
			contents := map[string]bool{}
			for _, photo := range [][]byte{body, append(bytes.Clone(body), 0)} {
				queued, err := svc.ProcessOrphanPhoto(t.Context(), userID, photo, PhotoMetadata{OriginalFilename: "photo.jpg", ContentType: "image/jpeg"})
				if err != nil || queued.Status != "queued" {
					t.Fatalf("result = %+v, error %v", queued, err)
				}
				item, err := svc.DB.GetImportQueueItem(t.Context(), queued.QueueEntryID, userID)
				if err != nil || item == nil {
					t.Fatalf("load queue item: %v", err)
				}
				id, _ := item.Metadata["file_store_id_thumb"].(string)
				if id == "" || previews[id] {
					t.Fatalf("preview file = %q, want one of its own", id)
				}
				previews[id] = true
				var hash string
				if err := pool.QueryRow(t.Context(), `SELECT file_hash FROM user_files WHERE id = $1`, id).Scan(&hash); err != nil {
					t.Fatal(err)
				}
				contents[hash] = true
			}
			if len(contents) != 1 {
				t.Fatal("the photos of this test must have equal previews")
			}
		})
	}
}

func TestParallelImportsQueuePhotoOnce(t *testing.T) {
	svc, _, userID, _ := newPhotoServiceStorageFixture(t)
	body := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 90, G: 20, B: 60, A: 255}, 90)
	const imports = 4
	statuses := make(chan string, imports)
	for range imports {
		go func() {
			result, err := svc.ProcessOrphanPhoto(t.Context(), userID, body, PhotoMetadata{OriginalFilename: "same.jpg", ContentType: "image/jpeg"})
			if err != nil {
				statuses <- err.Error()
				return
			}
			statuses <- result.Status
		}()
	}
	got := map[string]int{}
	for range imports {
		got[<-statuses]++
	}
	if got["queued"] != 1 || got["duplicate"] != imports-1 {
		t.Fatalf("results = %v, want one queued photo", got)
	}
}

func newPhotoServiceStorageFixture(t *testing.T) (*Service, *pgxpool.Pool, string, string) {
	return newPhotoServiceStorageFixtureForTarget(t, "local")
}

func newPhotoServiceStorageFixtureForTarget(t *testing.T, target string) (*Service, *pgxpool.Pool, string, string) {
	t.Helper()
	return newPhotoServiceStorageFixtureWithRetention(t, target, 1)
}

func newPhotoServiceStorageFixtureWithRetention(t *testing.T, target string, keepVersions int) (*Service, *pgxpool.Pool, string, string) {
	t.Helper()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	userID := insertImporterPhotoTestUser(t, pool)
	activityID := insertImporterPhotoTestActivity(t, db, userID)
	dir := t.TempDir()
	backend := shadowfs.NewLocalBackend(dir)
	var local, s3 shadowfs.StorageBackend
	switch target {
	case "local":
		local = backend
	case "s3":
		s3 = backend
	default:
		t.Fatalf("unknown target backend %q", target)
	}
	fs := shadowfs.NewUnifiedShadowFS(pool, local, s3, target, dir, shadowfs.NewSchemaRenderer(), nil, keepVersions, 0, "skadia-originals", "", "skadia-originals")
	return NewService(db, fs, nil), pool, userID, activityID
}

func insertImporterPhotoTestUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var userID string
	err := pool.QueryRow(context.Background(), `
		INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES (gen_random_uuid(), $1, $2, true, 'test')
		RETURNING id`,
		"photo-test-"+uuid.NewString(), "photo-test-"+uuid.NewString()+"@example.com",
	).Scan(&userID)
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	return userID
}

func insertImporterPhotoTestActivity(t *testing.T, db *database.DB, userID string) string {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	act, err := db.InsertActivity(context.Background(), userID, &model.ActivityData{
		SportType: "cycling",
		StartedAt: now,
		EndedAt:   now.Add(30 * time.Minute),
		FileHash:  uuid.NewString(),
	})
	if err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	return act.ID
}

func setPhotoPhashThreshold(t *testing.T, pool *pgxpool.Pool, userID string, threshold int) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO user_enrichment_settings (user_id, phash_threshold_bits)
		VALUES ($1, $2)
		ON CONFLICT (user_id) DO UPDATE SET phash_threshold_bits = EXCLUDED.phash_threshold_bits`,
		userID, threshold,
	); err != nil {
		t.Fatalf("set phash threshold: %v", err)
	}
}

func jpegPhotoTestBytes(t *testing.T, width, height int, c color.RGBA, quality int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(img, img.Bounds(), &image.Uniform{C: c}, image.Point{}, draw.Src)
	return encodeJPEGImage(t, img, quality)
}

func photoPatternImage(width, height int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			r := uint8(40 + (x * 150 / max(width-1, 1)))
			g := uint8(60 + (y * 130 / max(height-1, 1)))
			b := uint8(180 - ((x + y) * 90 / max(width+height-2, 1)))
			if x > width/3 && x < 2*width/3 && y > height/3 && y < 2*height/3 {
				r, g, b = 230, 80, 40
			}
			img.Set(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	return img
}

func encodeJPEGImage(t *testing.T, img image.Image, quality int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		t.Fatalf("jpeg encode: %v", err)
	}
	return buf.Bytes()
}

func encodePNGImage(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png encode: %v", err)
	}
	return buf.Bytes()
}

func encodeImageWithFFmpegOrSkip(t *testing.T, input []byte, inputExt, outputExt string) []byte {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skipf("ffmpeg not available: %v", err)
	}
	dir := t.TempDir()
	in := filepath.Join(dir, "input"+inputExt)
	out := filepath.Join(dir, "output"+outputExt)
	if err := os.WriteFile(in, input, 0o600); err != nil {
		t.Fatalf("write ffmpeg input: %v", err)
	}
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y", "-i", in, "-frames:v", "1", out)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("ffmpeg cannot encode %s: %v: %s", outputExt, err, string(output))
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read ffmpeg output: %v", err)
	}
	if len(data) == 0 {
		t.Skipf("ffmpeg produced empty %s fixture", outputExt)
	}
	return data
}

func generateTestVideoOrSkip(t *testing.T, width, height int, durationSeconds int) []byte {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skipf("ffmpeg not available: %v", err)
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "video.mp4")
	size := strconv.Itoa(width) + "x" + strconv.Itoa(height)
	cmd := exec.Command("ffmpeg",
		"-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi",
		"-i", "testsrc=size="+size+":rate=10:duration="+strconv.Itoa(durationSeconds),
		"-pix_fmt", "yuv420p",
		out,
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("ffmpeg cannot create mp4 fixture: %v: %s", err, string(output))
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read video fixture: %v", err)
	}
	if len(data) == 0 {
		t.Skip("ffmpeg produced empty mp4 fixture")
	}
	return data
}

func installFailingImportQueueResolveTrigger(t *testing.T, pool *pgxpool.Pool, queueEntryID string) {
	t.Helper()
	triggerName := "trg_fail_import_queue_resolve_" + strings.ReplaceAll(uuid.NewString(), "-", "_")
	functionName := "fail_import_queue_resolve_" + strings.ReplaceAll(uuid.NewString(), "-", "_")
	if _, err := pool.Exec(context.Background(), `
		CREATE FUNCTION `+functionName+`() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.id = '`+queueEntryID+`'::uuid AND NEW.status = 'resolved' THEN
				RAISE EXCEPTION 'forced queue resolve failure';
			END IF;
			RETURN NEW;
		END;
		$$;
		CREATE TRIGGER `+triggerName+`
			BEFORE UPDATE ON import_queue
			FOR EACH ROW EXECUTE FUNCTION `+functionName+`();
	`); err != nil {
		t.Fatalf("install failing import_queue trigger: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS `+triggerName+` ON import_queue`)
		_, _ = pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS `+functionName+`()`)
	})
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func photoFileID(t *testing.T, pool *pgxpool.Pool, photoID string) string {
	t.Helper()
	var fileID string
	if err := pool.QueryRow(context.Background(),
		`SELECT COALESCE(file_id::text, '') FROM activity_photos WHERE id = $1`,
		photoID,
	).Scan(&fileID); err != nil {
		t.Fatalf("select photo file_id: %v", err)
	}
	return fileID
}

func activeMediaCount(t *testing.T, pool *pgxpool.Pool, userID string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `
		SELECT COUNT(*) FROM user_files
		WHERE user_id = $1 AND file_type = 'media' AND status = 'active'`,
		userID,
	).Scan(&count); err != nil {
		t.Fatalf("count active media: %v", err)
	}
	return count
}

func activityPhotoRowCount(t *testing.T, pool *pgxpool.Pool, userID string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `
		SELECT COUNT(*) FROM activity_photos
		WHERE user_id = $1`,
		userID,
	).Scan(&count); err != nil {
		t.Fatalf("count activity_photos: %v", err)
	}
	return count
}

func assertUserFileStatus(t *testing.T, pool *pgxpool.Pool, userID, fileID, wantStatus, wantReplacedBy string) {
	t.Helper()
	var status, replacedBy string
	if err := pool.QueryRow(context.Background(), `
		SELECT status, COALESCE(replaced_by::text, '')
		FROM user_files
		WHERE id = $1 AND user_id = $2`,
		fileID, userID,
	).Scan(&status, &replacedBy); err != nil {
		t.Fatalf("select user_file %s: %v", fileID, err)
	}
	if status != wantStatus {
		t.Fatalf("user_file %s status = %q, want %q", fileID, status, wantStatus)
	}
	if replacedBy != wantReplacedBy {
		t.Fatalf("user_file %s replaced_by = %q, want %q", fileID, replacedBy, wantReplacedBy)
	}
}

func fileHashForUserFile(t *testing.T, pool *pgxpool.Pool, userID, fileID string) string {
	t.Helper()
	var hash string
	if err := pool.QueryRow(context.Background(), `
		SELECT COALESCE(file_hash, '')
		FROM user_files
		WHERE id = $1 AND user_id = $2`,
		fileID, userID,
	).Scan(&hash); err != nil {
		t.Fatalf("select user_file hash: %v", err)
	}
	return hash
}

func activePhotoDerivedFileID(t *testing.T, pool *pgxpool.Pool, userID, photoID, fileType string) string {
	t.Helper()
	var fileID string
	if err := pool.QueryRow(context.Background(), `
		SELECT COALESCE(id::text, '')
		FROM user_files
		WHERE user_id = $1 AND parent_type = 'photo' AND parent_id = $2
		  AND file_type = $3 AND status = 'active'
		ORDER BY created_at DESC
		LIMIT 1`,
		userID, photoID, fileType,
	).Scan(&fileID); err != nil {
		t.Fatalf("select active %s for photo: %v", fileType, err)
	}
	return fileID
}

func activeQueuedMediaCount(t *testing.T, pool *pgxpool.Pool, userID string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `
		SELECT COUNT(*) FROM user_files
		WHERE user_id = $1 AND file_type = 'media' AND status = 'active'
		  AND parent_type IS NULL`,
		userID,
	).Scan(&count); err != nil {
		t.Fatalf("count queued media files: %v", err)
	}
	return count
}

func setPhotoClipEmbedding(t *testing.T, pool *pgxpool.Pool, photoID string) {
	t.Helper()
	zeros := "[" + strings.TrimRight(strings.Repeat("0,", 1152), ",") + "]"
	if _, err := pool.Exec(context.Background(),
		`UPDATE activity_photos SET clip_embedding = $1::vector WHERE id = $2`,
		zeros, photoID,
	); err != nil {
		t.Fatalf("set clip embedding: %v", err)
	}
}

type recordingPhotoEmbedPublisher struct {
	events        []event.PhotoEmbedEvent
	beforePublish func()
}

func (p *recordingPhotoEmbedPublisher) PublishPhotoEmbed(ev event.PhotoEmbedEvent) error {
	if p.beforePublish != nil {
		p.beforePublish()
	}
	p.events = append(p.events, ev)
	return nil
}

func TestProcessPhotoExactDuplicateReattachIsAtomicWithMetadata(t *testing.T) {
	ctx := context.Background()
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
	body := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 80, G: 70, B: 150, A: 255}, 90)
	meta := PhotoMetadata{OriginalFilename: "atomic-photo.jpg", ContentType: "image/jpeg"}
	created, err := svc.ProcessPhoto(ctx, userID, activityID, body, meta)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activity_photos SET activity_id = NULL WHERE id = $1`, created.PhotoID); err != nil {
		t.Fatal(err)
	}
	triggerName := "fail_photo_metadata_" + strings.ReplaceAll(uuid.NewString(), "-", "_")
	if _, err := pool.Exec(ctx, `CREATE FUNCTION `+triggerName+`() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.id = '`+created.PhotoID+`'::uuid AND NEW.taken_at IS DISTINCT FROM OLD.taken_at THEN
				RAISE EXCEPTION 'forced photo metadata failure';
			END IF;
			RETURN NEW;
		END; $$;
		CREATE TRIGGER `+triggerName+` BEFORE UPDATE ON activity_photos
		FOR EACH ROW EXECUTE FUNCTION `+triggerName+`()`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DROP TRIGGER IF EXISTS `+triggerName+` ON activity_photos`)
		_, _ = pool.Exec(ctx, `DROP FUNCTION IF EXISTS `+triggerName+`() `)
	})
	takenAt := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	meta.TakenAt = &takenAt
	if _, err := svc.ProcessPhoto(ctx, userID, activityID, body, meta); err == nil {
		t.Fatal("expected metadata persistence failure")
	}
	var gotActivityID *string
	var gotTakenAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT activity_id::text, taken_at FROM activity_photos WHERE id = $1`, created.PhotoID).Scan(&gotActivityID, &gotTakenAt); err != nil {
		t.Fatal(err)
	}
	if gotActivityID != nil || gotTakenAt != nil {
		t.Fatalf("failed metadata write must preserve detached photo: activity=%v, taken_at=%v", gotActivityID, gotTakenAt)
	}
	if _, err := pool.Exec(ctx, `DROP TRIGGER `+triggerName+` ON activity_photos`); err != nil {
		t.Fatal(err)
	}
	result, err := svc.ProcessPhoto(ctx, userID, activityID, body, meta)
	if err != nil {
		t.Fatal(err)
	}
	if result.ActivityID != activityID || result.Status != "duplicate_exact" {
		t.Fatalf("successful retry = %#v", result)
	}
	if err := pool.QueryRow(ctx, `SELECT activity_id::text, taken_at FROM activity_photos WHERE id = $1`, created.PhotoID).Scan(&gotActivityID, &gotTakenAt); err != nil {
		t.Fatal(err)
	}
	if gotActivityID == nil || *gotActivityID != activityID || gotTakenAt == nil || !gotTakenAt.Equal(takenAt) {
		t.Fatalf("retry must persist attachment and metadata: activity=%v, taken_at=%v", gotActivityID, gotTakenAt)
	}
}

func TestProcessPhotoExactDuplicateWaitsForMutationLock(t *testing.T) {
	ctx := context.Background()
	svc, _, userID, activityID := newPhotoServiceStorageFixture(t)
	body := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 80, G: 120, B: 160, A: 255}, 90)
	meta := PhotoMetadata{OriginalFilename: "locked-photo.jpg", ContentType: "image/jpeg"}
	if _, err := svc.ProcessPhoto(ctx, userID, activityID, body, meta); err != nil {
		t.Fatal(err)
	}
	unlock, err := svc.lockUserPhotoDedup(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	deadlineCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := svc.ProcessPhoto(deadlineCtx, userID, activityID, body, meta); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "photo dedup local lock") {
		t.Fatalf("exact duplicate must expire at the held mutation lock, got %v", err)
	}
	unlock()
	if result, err := svc.ProcessPhoto(ctx, userID, activityID, body, meta); err != nil || result.Status != "duplicate_exact" {
		t.Fatalf("exact duplicate retry after unlock = %+v, %v", result, err)
	}
}

func TestResolveQueuedPhotoHoldsMutationLockThroughCleanup(t *testing.T) {
	for _, failResolve := range []bool{false, true} {
		t.Run(strconv.FormatBool(failResolve), func(t *testing.T) {
			ctx := context.Background()
			svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
			body := jpegPhotoTestBytes(t, 24, 24, color.RGBA{R: 40, G: 90, B: 170, A: 255}, 90)
			queued, err := svc.ProcessOrphanPhoto(ctx, userID, body, PhotoMetadata{
				OriginalFilename: "queued-lock.jpg", ContentType: "image/jpeg",
			})
			if err != nil {
				t.Fatal(err)
			}
			if failResolve {
				installFailingImportQueueResolveTrigger(t, pool, queued.QueueEntryID)
			}
			checked := false
			svc.ShadowFS = &photoCleanupLockObserver{ShadowFS: svc.ShadowFS, beforeDelete: func(cleanupCtx context.Context) {
				checked = true
				if deadline, ok := cleanupCtx.Deadline(); !ok || time.Until(deadline) > time.Minute {
					t.Fatal("queue cleanup must have a bounded deadline while holding its lock")
				}
				conn, err := pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Release()
				var available bool
				key := "activity_photo_dedup:" + userID
				if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`, key).Scan(&available); err != nil {
					t.Fatal(err)
				}
				if available {
					_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, key)
					t.Error("queue cleanup must retain the photo mutation lock")
				}
			}}
			_, err = svc.ResolveQueuedPhoto(ctx, userID, queued.QueueEntryID, activityID)
			if (err != nil) != failResolve {
				t.Fatalf("resolve error = %v, want failure %v", err, failResolve)
			}
			if !checked {
				t.Fatal("expected storage cleanup")
			}
		})
	}
}

type photoCleanupLockObserver struct {
	shadowfs.ShadowFS
	beforeDelete func(context.Context)
}

func (s *photoCleanupLockObserver) Delete(ctx context.Context, userID, fileID string) error {
	s.beforeDelete(ctx)
	return s.ShadowFS.Delete(ctx, userID, fileID)
}

type photoReplacementStorageObserver struct {
	shadowfs.ShadowFS
	afterPut      func(shadowfs.FileEntry, shadowfs.FileRecord)
	beforeArchive func(oldID, newID string)
}

func (s *photoReplacementStorageObserver) Put(ctx context.Context, entry shadowfs.FileEntry, r io.Reader) (shadowfs.FileRecord, error) {
	rec, err := s.ShadowFS.Put(ctx, entry, r)
	if err == nil && s.afterPut != nil {
		s.afterPut(entry, rec)
	}
	return rec, err
}

func (s *photoReplacementStorageObserver) Archive(ctx context.Context, userID, oldID, newID string) error {
	if s.beforeArchive != nil {
		s.beforeArchive(oldID, newID)
	}
	return s.ShadowFS.Archive(ctx, userID, oldID, newID)
}

func TestProcessPhotoReplacementCancellationBeforeCommitKeepsOriginal(t *testing.T) {
	svc, pool, userID, activityID := newPhotoServiceStorageFixture(t)
	setPhotoPhashThreshold(t, pool, userID, 64)
	small := encodeJPEGImage(t, photoPatternImage(300, 300), 90)
	created, err := svc.ProcessPhoto(context.Background(), userID, activityID, small, PhotoMetadata{
		OriginalFilename: "small.jpg", ContentType: "image/jpeg",
	})
	if err != nil {
		t.Fatal(err)
	}
	oldID := photoFileID(t, pool, created.PhotoID)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var attemptedID string
	svc.ShadowFS = &photoReplacementStorageObserver{
		ShadowFS: svc.ShadowFS,
		afterPut: func(entry shadowfs.FileEntry, rec shadowfs.FileRecord) {
			if entry.FileType == "media" {
				attemptedID = rec.ID
				cancel()
			}
		},
		beforeArchive: func(oldID, newID string) {
			t.Fatal("canceled replacement archived the previous file")
		},
	}
	large := encodeJPEGImage(t, photoPatternImage(600, 600), 90)
	_, err = svc.ProcessPhoto(ctx, userID, activityID, large, PhotoMetadata{
		OriginalFilename: "large.jpg", ContentType: "image/jpeg",
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("replacement error = %v, want caller cancellation", err)
	}
	if attemptedID == "" || attemptedID == oldID {
		t.Fatal("test did not reach new-original storage before cancellation")
	}
	if got := photoFileID(t, pool, created.PhotoID); got != oldID {
		t.Fatalf("canceled replacement changed original to %q, want %q", got, oldID)
	}
	assertUserFileStatus(t, pool, userID, oldID, "active", "")
	if got := activeMediaCount(t, pool, userID); got != 1 {
		t.Fatalf("canceled replacement left %d active originals, want 1", got)
	}
}
