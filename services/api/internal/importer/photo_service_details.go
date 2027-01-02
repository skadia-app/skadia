package importer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/photofile"
	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

// photoFile is a photo or video to import: what its source says about it, with
// the type of the file always set, and what the file says itself.
type photoFile struct {
	data   []byte
	hash   string // SHA-256
	source PhotoMetadata
	own    photofile.Metadata
}

func (f photoFile) size() int64 { return int64(len(f.data)) }

// readPhotoFile reads what the import needs to know from the file. It takes
// long enough to be done before the photos of the account are locked.
func readPhotoFile(data []byte, source PhotoMetadata) photoFile {
	if source.ContentType == "" {
		source.ContentType, _ = photofile.DetectMediaType(data, source.OriginalFilename)
	}
	sum := sha256.Sum256(data)
	file := photoFile{data: data, hash: hex.EncodeToString(sum[:]), source: source}
	if strings.HasPrefix(source.ContentType, "image/") {
		file.own = photofile.ReadMetadata(data, source.ContentType)
	}
	return file
}

// photoDetails is when and where a photo was taken, as stored with it. lat and
// lng are both set or both nil. Without them there is no locationSource.
type photoDetails struct {
	takenAt        *time.Time
	lat, lng       *float64
	locationSource string // "exif" | "activity_track" | "" for a place the source names
}

// place returns where the photo was taken. The file counts before its source.
func (f photoFile) place() (lat, lng *float64, locationSource string) {
	if f.own.Lat != nil {
		return f.own.Lat, f.own.Lng, "exif"
	}
	if f.source.Lat != nil && f.source.Lng != nil {
		return f.source.Lat, f.source.Lng, ""
	}
	return nil, nil, ""
}

// photoHolder is the activity a photo is on or comes to.
type photoHolder struct {
	id string
	database.PhotoActivity
	// foundByTime says that the time of the photo, read in the time zone of the
	// account, led to the activity.
	foundByTime bool
}

// photoHolder returns an activity of the user, or nil without an ID.
func (s *Service) photoHolder(ctx context.Context, userID, activityID string) (*photoHolder, error) {
	if activityID == "" {
		return nil, nil
	}
	activity, err := s.DB.GetPhotoActivity(ctx, userID, activityID)
	if err != nil {
		return nil, err
	}
	return &photoHolder{id: activityID, PhotoActivity: activity}, nil
}

// photoDetails returns when and where a photo was taken that is on holder, or
// comes to it. stored is what is already known about it. A nil holder stands
// for an activity the file was not meant for, or for a photo without one: then
// neither a time without an offset nor a track says anything about the photo.
func (s *Service) photoDetails(ctx context.Context, userID string, holder *photoHolder, file photoFile, stored database.PhotoHashRow) (photoDetails, error) {
	var details photoDetails
	switch captured := file.own.TakenAt; {
	case captured == nil:
		details.takenAt = file.source.TakenAt
	case captured.Local && holder == nil:
		// The time of the source does not help either: in a question it is this
		// clock reading in the time zone of the account.
	default:
		at, err := photoInstant(ctx, s.DB, userID, *captured, holder)
		if err != nil {
			return photoDetails{}, err
		}
		details.takenAt = &at
	}
	details.lat, details.lng, details.locationSource = file.place()

	at := stored.TakenAt
	if at == nil {
		at = details.takenAt
	}
	hasPlace := details.lat != nil || stored.Lat != nil && stored.Lng != nil
	if holder == nil || at == nil || hasPlace {
		return details, nil
	}
	place, err := s.DB.EstimatePhotoPlace(ctx, userID, holder.id, *at)
	if err != nil {
		if ctx.Err() != nil {
			return photoDetails{}, err
		}
		slog.Warn("importer: place of a photo not found on the track", "activity", holder.id, "reason", importdiag.LogReason(err))
		return details, nil
	}
	if place != nil {
		details.lat, details.lng, details.locationSource = &place.Lat, &place.Lng, "activity_track"
	}
	return details, nil
}

// photoInstant returns when a photo was taken. A time without an offset is
// read in the time zone of the activity, or in that of the account if the
// activity has no usable one, was only found by this time or is nil. In an
// hour that clocks show twice, the reading during the activity counts, or else
// the earlier one.
func photoInstant(ctx context.Context, db *database.DB, userID string, captured photofile.CaptureTime, holder *photoHolder) (time.Time, error) {
	if !captured.Local {
		return captured.Time, nil
	}
	var zone *time.Location
	if holder != nil && !holder.foundByTime {
		zone, _ = timezone.LoadRecorded(holder.TimeZone)
	}
	if zone == nil {
		name, err := db.AccountTimeZone(ctx, userID)
		if err != nil {
			return time.Time{}, err
		}
		_, zone = timezone.Resolve(name)
	}
	earlier, later := timezone.ClockTimes(captured.Time, zone)
	if holder != nil && !holder.during(earlier) && holder.during(later) {
		return later.UTC(), nil
	}
	return earlier.UTC(), nil
}

func (h *photoHolder) during(at time.Time) bool {
	return !at.Before(h.Window.Start) && !at.After(h.Window.End)
}

// PhotoSearchTime returns the time to search the activity of a photo with, or
// nil if its file has none. Without an offset it is read in the time zone of
// the account. Import the photo with PhotoProcessOptions.FoundByTime then.
func PhotoSearchTime(ctx context.Context, db *database.DB, userID string, captured *photofile.CaptureTime) (*time.Time, error) {
	if captured == nil {
		return nil, nil
	}
	at, err := photoInstant(ctx, db, userID, *captured, nil)
	if err != nil {
		return nil, err
	}
	return &at, nil
}

// fillPhotoDetails adds what a stored photo lacks. A place is only added as a
// whole: a photo with half a place has none, and its source says nothing.
func fillPhotoDetails(ctx context.Context, q database.Querier, userID, photoID string, details photoDetails) error {
	if details.takenAt == nil && details.lat == nil {
		return nil
	}
	if _, err := q.Exec(ctx, `
		UPDATE activity_photos
		SET taken_at        = COALESCE(taken_at, $3::timestamptz),
		    lat             = CASE WHEN lat IS NULL OR lng IS NULL THEN $4::double precision ELSE lat END,
		    lng             = CASE WHEN lat IS NULL OR lng IS NULL THEN $5::double precision ELSE lng END,
		    location_source = CASE WHEN lat IS NULL OR lng IS NULL THEN NULLIF($6, '') ELSE location_source END
		WHERE id = $1 AND user_id = $2`,
		photoID, userID, details.takenAt, details.lat, details.lng, details.locationSource,
	); err != nil {
		return fmt.Errorf("fill time and place of a photo: %w", err)
	}
	return nil
}
