package importer

import (
	"context"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// SportSnapshot is the sport one source reports for an activity.
type SportSnapshot struct {
	Sport      string
	SubType    string
	IsElectric bool
	IsIndoor   bool
	IsVirtual  bool
}

// SportSnapshotOf returns the sport currently set on parsed activity data.
func SportSnapshotOf(data *model.ActivityData) SportSnapshot {
	return SportSnapshot{
		Sport:      data.SportType,
		SubType:    data.SubType,
		IsElectric: data.IsElectric,
		IsIndoor:   data.IsIndoor,
		IsVirtual:  data.IsVirtual,
	}
}

// StoredSport returns the sport of a stored activity and the service or file
// format it came from, empty if unknown.
func StoredSport(a *model.Activity) (SportSnapshot, string) {
	stored := SportSnapshot{Sport: a.SportType, IsElectric: a.IsElectric, IsIndoor: a.IsIndoor, IsVirtual: a.IsVirtual}
	if a.SubType != nil {
		stored.SubType = *a.SubType
	}
	switch {
	case a.StravaActivityID != nil:
		return stored, "strava"
	case a.KomootTourID != nil:
		return stored, "komoot"
	case a.OriginalFileFormat != nil:
		return stored, *a.OriginalFileFormat
	}
	return stored, ""
}

// linkedServices returns the connected services that know a stored activity.
func linkedServices(a *model.Activity) []string {
	var services []string
	if a.GarminActivityID != nil {
		services = append(services, "garmin")
	}
	if a.StravaActivityID != nil {
		services = append(services, "strava")
	}
	if a.KomootTourID != nil {
		services = append(services, "komoot")
	}
	return services
}

// IsSpecific reports whether the snapshot names a single known sport.
func (s SportSnapshot) IsSpecific() bool {
	return !sport.IsUnspecified(s.Sport) && s.Sport != "multisport"
}

// DetailsDiffer reports whether two sources that agree on the sport name
// different specific subtypes or modifiers. A missing subtype is no difference.
func (s SportSnapshot) DetailsDiffer(other SportSnapshot) bool {
	return s.SubTypesDiffer(other) || s.IsElectric != other.IsElectric || s.IsIndoor != other.IsIndoor || s.IsVirtual != other.IsVirtual
}

// SubTypesDiffer reports whether both sources name a specific subtype and the
// two are not the same.
func (s SportSnapshot) SubTypesDiffer(other SportSnapshot) bool {
	return s.HasSubType() && other.HasSubType() && s.SubType != other.SubType
}

// HasSubType reports whether the subtype says more than the sport.
func (s SportSnapshot) HasSubType() bool {
	return sport.CanonicalSubTypeID(s.SubType) != ""
}

// SportConflict is the question which of two reported sports an activity has.
type SportConflict struct {
	PlatformSource string // connected service that reported Platform
	Platform       SportSnapshot
	FileSource     string // file format or service that reported File
	File           SportSnapshot
}

func fileSide(q *model.SportConflictMeta) SportSnapshot {
	return SportSnapshot{
		Sport: q.FileSport, SubType: q.FileSubType,
		IsElectric: q.FileIsElectric, IsIndoor: q.FileIsIndoor, IsVirtual: q.FileIsVirtual,
	}
}

func platformSide(q *model.SportConflictMeta) SportSnapshot {
	return SportSnapshot{
		Sport: q.PlatformSport, SubType: q.PlatformSubType,
		IsElectric: q.PlatformIsElectric, IsIndoor: q.PlatformIsIndoor, IsVirtual: q.PlatformIsVirtual,
	}
}

// QueueSportConflict adds the conflict to the user's import queue unless one is
// already pending for the activity.
func QueueSportConflict(ctx context.Context, db *database.DB, userID, activityID string, c SportConflict) error {
	_, err := db.ReportSportConflict(ctx, userID, activityID, c.metadata(activityID), nil)
	return err
}

func (c SportConflict) metadata(activityID string) map[string]any {
	return map[string]any{
		"activity_id":          activityID,
		"file_sport":           c.File.Sport,
		"file_sub_type":        c.File.SubType,
		"file_is_electric":     c.File.IsElectric,
		"file_is_indoor":       c.File.IsIndoor,
		"file_is_virtual":      c.File.IsVirtual,
		"file_source":          c.FileSource,
		"platform_sport":       c.Platform.Sport,
		"platform_sub_type":    c.Platform.SubType,
		"platform_is_electric": c.Platform.IsElectric,
		"platform_is_indoor":   c.Platform.IsIndoor,
		"platform_is_virtual":  c.Platform.IsVirtual,
		"platform_source":      c.PlatformSource,
	}
}
